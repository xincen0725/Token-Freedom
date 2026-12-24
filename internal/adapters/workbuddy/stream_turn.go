// Package workbuddy — P8 stream-orchestration slice: the per-account turn
// bookkeeping the legacy stream() loop performs (legacy
// providers/workbuddy_native.py stream lines 3081-3247, _acquire/_release
// 2395-2446, _stream_on_account 3249-3328).
//
// The legacy loop is an asyncio generator; Go has no coroutines to suspend
// inside a callback, so the loop is expressed as a synchronous RunTurn that
// takes callbacks (the attempt, the emit sink, a sleep) and returns the
// failure that stopped it. The decisions are the same:
//
//   - a failure before the first event may move to another account when the
//     classifier marks it retryable — a rate window on one account is
//     exactly the case a pool exists for;
//   - a failure after the first event cannot move: the client already saw
//     bytes, and replaying a different account's answer would duplicate them;
//   - a pinned account never rotates, because the caller asked for it.
package workbuddy

import (
	"sync"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/classify"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/scheduler"
)

// WorkbuddyRPM is the per-account per-minute request budget (legacy
// RPM_LIMIT, env APIHUB_WORKBUDDY_RPM, default 30).
const WorkbuddyRPM = 30

// QueueTimeoutDefault is the legacy queue_timeout_seconds default.
const QueueTimeoutDefault = 30.0

// StreamOptions tune one RunTurn call.
type StreamOptions struct {
	Platform string
	Realm    string
	// SessionKey is the client-named key, "" when nameless.
	SessionKey string
	// AffinityKey is the resolved conversation key: the client's when named,
	// else derived from the message head (affinitykey.ResolveKey).
	AffinityKey string
	Model       string
	// Pinned is an explicit account the caller demanded: it never rotates.
	Pinned *AccountFields
	// Free says the requested model costs no credits on this realm.
	Free        bool
	TokenLimit  int
	CreditLimit int
	WindowDays  float64
	ShareWindow float64
	// StateDir is the accounts directory for persisted caps; "" = in-memory.
	StateDir string
	// Held is the shared in-flight credit ledger; nil allocates a local one.
	Held *HeldCredits
	// Cost is the precheck reservation for one turn (0 for free models).
	Cost float64
	// Estimate is the per-request credit estimate (used when Precheck is on).
	Estimate func() float64
	// Now returns the wall clock; nil uses time.Now.
	Now func() float64
	// Sleep waits; nil means no wait (tests).
	Sleep func(float64)
	// Limits is the guard table; nil means every guard off.
	Limits AccountLimitsView
	// Picker holds the rotation cursor and the affinity table across turns;
	// nil allocates one for this turn only.
	Picker *Picker
	// Share is the expiring layer's 60 s pick counter; nil allocates one.
	Share *ShareCounter
	// Slots is the per-account in-flight ceiling (0 = unlimited).
	Slots int
	// SlotTable is a shared ceiling table across turns; non-nil overrides
	// Slots so concurrent turns see the same slots.
	SlotTable *SlotTable
	// QueueTimeout is the RPM queue budget in seconds (0 reads as 30).
	QueueTimeout float64
	// CarriedOldKey / CarriedNewKey are the (old,new) pair to carry the
	// binding across the one head change (affinitykey.CarriedKey); both
	// empty on every other turn.
	CarriedOldKey string
	CarriedNewKey string
	// Rollup is the daily-guard ledger roll-up (legacy _apply_guards reads
	// today's tokens/credits from it). nil leaves the daily counters at zero,
	// the same as a gateway with no ledger directory.
	Rollup *DayRollupCache
	// Location is the zone whose midnight starts "today"; nil = time.Local.
	Location *time.Location
}

// AccountLimitsView is the guard table's read surface (guards.AccountLimits
// satisfies it; the interface keeps this package testable without a file).
type AccountLimitsView interface {
	ReserveCredits(platform string) int
	NewSessionThreshold(platform string) int
	PrecheckEnabled(platform string) bool
	MinEstimateCredits(platform string) int
	BalanceStaleHours(platform string) int
}

// ShareCounter is the expiring layer's pick counter (scheduler.ShareCap).
type ShareCounter = scheduler.ShareCap

// TurnAttempt is one attempt on one account: emit events, return whether
// any event reached the sink and the failure that stopped the stream (nil
// when it finished).
type TurnAttempt func(account *AccountFields, emit func(contracts.CanonicalEvent) error) (emitted bool, failure *StreamFailure)

// StreamFailure is the failure that stops a turn: the ApiError code, the
// classified decision (nil when the attempt could not classify), and the
// message the caller reads.
type StreamFailure struct {
	Code     string
	Message  string
	Status   int
	Decision *classify.FailureDecision
	// RetryAfter is the upstream's stated wait when it gave one.
	RetryAfter *float64
	// ResetAt is the instant the model window reopens (0 when none).
	ResetAt float64
}

func (f *StreamFailure) Error() string {
	if f.Message != "" {
		return f.Message
	}
	return f.Code
}

// ErrNoCapacity is the refusal when the pool has no usable account.
type ErrNoCapacity struct {
	// Message is the operator-facing reason ("no ready workbuddy account" or
	// the model-wall variant with a reset time).
	Message string
	// AllModelWalls is true when every ready account spent this model's daily
	// allowance and the earliest reset instant is ResetAt.
	AllModelWalls bool
	ResetAt       float64
}

func (e *ErrNoCapacity) Error() string { return e.Message }

// ErrPoolBusy is the refusal when every candidate's concurrency slot is
// held: 429 with Retry-After=5, not 503 (the pool is saturated, not down).
type ErrPoolBusy struct {
	Message    string
	RetryAfter float64
}

func (e *ErrPoolBusy) Error() string { return e.Message }

// RunTurn serves one turn with account rotation.
//
// It is the legacy stream() without the asyncio: candidates come from the
// picker, each one is admitted through the RPM window and its concurrency
// slot, precheck reserves the estimated credits, one pick is recorded on the
// share counter, the attempt runs, and a retryable failure before the first
// event moves on while the failed account is noted (cooled, parked, banned
// — decided by the classifier). Returns nil when an attempt finished, a
// *StreamFailure when the last failure is terminal, *ErrNoCapacity when no
// account can serve, or *ErrPoolBusy when every slot is held.
func RunTurn(
	accounts []AccountFields,
	opts StreamOptions,
	attempt TurnAttempt,
	emit func(contracts.CanonicalEvent) error,
) error {
	if emit == nil {
		emit = func(contracts.CanonicalEvent) error { return nil }
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() float64 { return float64(time.Now().UnixNano()) / 1e9 }
	}
	if opts.Held == nil {
		opts.Held = &HeldCredits{}
	}
	picker := opts.Picker
	if picker == nil {
		picker = NewPicker()
	}
	if opts.Share != nil {
		picker.share = opts.Share
	} else if picker.share == nil {
		picker.share = scheduler.NewShareCap(60)
	}
	if picker.affinity == nil {
		picker.affinity = scheduler.NewSessionAffinity(1800, 5000, 3, nowFn)
	}
	share := picker.share
	slots := opts.SlotTable
	if slots == nil {
		slots = NewSlotTable(opts.Slots)
	}
	// Guards are pushed per pick — the console saves without a restart.
	// The caller's slice is the live account table: every mutation (cooldown,
	// ban, RPM stamp, precheck) must land on the caller's element, not on a
	// picker copy.
	byUID := make(map[string]*AccountFields, len(accounts))
	rollup := map[string]DayUsage{}
	now := nowFn()
	if opts.Rollup != nil {
		rollup = opts.Rollup.Totals(now, opts.Location)
	}
	for index := range accounts {
		applyGuardsTo(&accounts[index], opts.Limits, opts.Platform)
		used, present := rollup[accounts[index].UID]
		ApplyDayUsage(&accounts[index], used, present)
		if _, seen := byUID[accounts[index].UID]; !seen {
			byUID[accounts[index].UID] = &accounts[index]
		}
	}
	affinityKey := opts.AffinityKey
	if affinityKey == "" {
		affinityKey = opts.SessionKey
	}
	var candidates []AccountFields
	if opts.Pinned != nil {
		pinned := *opts.Pinned
		applyGuardsTo(&pinned, opts.Limits, opts.Platform)
		if live, ok := byUID[pinned.UID]; ok {
			pinned = *live
		}
		candidates = []AccountFields{pinned}
	} else {
		candidates = picker.Candidates(accounts, CandidateOptions{
			Platform: opts.Platform, Realm: opts.Realm, SessionKey: affinityKey,
			Model: opts.Model, Free: opts.Free, TokenLimit: opts.TokenLimit,
			CreditLimit: opts.CreditLimit, WindowDays: opts.WindowDays,
			ShareCapPercent: opts.ShareWindow, Cost: opts.Cost,
		}, now)
	}
	if len(candidates) == 0 {
		return noCapacityError(accounts, opts, now)
	}

	var last *StreamFailure
	for index := range candidates {
		picked := candidates[index]
		live := byUID[picked.UID]
		if live == nil {
			copyOf := picked
			live = &copyOf
		}
		held, ok := slots.acquire(live, opts.QueueTimeout, opts.Sleep, nowFn)
		if !ok {
			continue
		}
		_ = held
		reserved := 0.0
		if live.Precheck && !opts.Free {
			if opts.Estimate != nil {
				reserved = opts.Estimate()
			}
			opts.Held.Hold(live.UID, reserved)
		}
		// One pick, one mark: the expiring layer's 60 s share cap counts
		// selections, not successes.
		share.Record(live.UID, now)
		emitted, failure := attempt(live, emit)
		if failure == nil {
			live.MarkModelOK(opts.Model, opts.StateDir)
			if affinityKey != "" {
				// Only a served turn binds: an attempt that failed before
				// emitting anything has not warmed this account's prefix.
				key := scheduler.AffinityKey(opts.Platform, opts.Realm, affinityKey)
				if key != "" {
					picker.affinity.Bind(key, live.UID)
				}
				if opts.CarriedOldKey != "" && opts.CarriedNewKey != "" {
					// Turn 1's key hashes the opening; turn 2's hashes one
					// message more. Carry the binding across that one turn so
					// the conversation does not go cold.
					oldKey := scheduler.AffinityKey(opts.Platform, opts.Realm, opts.CarriedOldKey)
					newKey := scheduler.AffinityKey(opts.Platform, opts.Realm, opts.CarriedNewKey)
					picker.affinity.Carry(oldKey, newKey)
				}
			}
			slots.release(live.UID)
			if reserved > 0 {
				opts.Held.Release(live.UID, reserved)
			}
			return nil
		}
		noteStreamFailure(live, failure, opts, nowFn())
		if affinityKey != "" {
			key := scheduler.AffinityKey(opts.Platform, opts.Realm, affinityKey)
			if key != "" {
				// Demote, not unbind: the accounts behind this one may still
				// hold the conversation's prefix, so they stay ahead of the
				// cold tail.
				target := live.UID
				picker.affinity.Demote(key, &target)
			}
		}
		decision := failure.Decision
		if decision == nil {
			decision = classify.DecisionForCode(failure.Code)
		}
		retryable := decision != nil && decision.Retryable && !emitted && opts.Pinned == nil
		slots.release(live.UID)
		if reserved > 0 {
			opts.Held.Release(live.UID, reserved)
		}
		if !retryable {
			return failure
		}
		last = failure
	}
	if last != nil {
		return last
	}
	return &ErrPoolBusy{
		Message:    "provider " + quoteSlot(opts.Platform) + " has no workbuddy account with a free concurrency slot",
		RetryAfter: 5.0,
	}
}

// noCapacityError distinguishes the two causes an operator cannot act on if
// told the wrong one: an empty pool, or every ready account having spent
// this model's daily allowance while otherwise healthy — say which, and say
// when it clears.
func noCapacityError(accounts []AccountFields, opts StreamOptions, now float64) error {
	name := BareModelName(opts.Model)
	walls := []float64{}
	for _, account := range accounts {
		face := AccountFaceOf(account, now)
		if !face.ReadyAt(now) {
			continue
		}
		entry := account.ModelQuota[name]
		if entry == nil {
			continue
		}
		stamp, _ := jsonNumber(entry["reset_at"])
		if stamp > now {
			walls = append(walls, stamp)
		}
	}
	if len(walls) > 0 {
		earliest := walls[0]
		for _, stamp := range walls[1:] {
			if stamp < earliest {
				earliest = stamp
			}
		}
		when := time.Unix(int64(earliest), 0).Local().Format("01-02 15:04")
		return &ErrNoCapacity{
			Message:       "workbuddy 全部账号的 " + name + " 均已到当日上限，最早 " + when + " 恢复；换一个模型可继续",
			AllModelWalls: true, ResetAt: earliest,
		}
	}
	return &ErrNoCapacity{Message: "provider " + quoteSlot(opts.Platform) + " has no ready workbuddy account"}
}

func noteStreamFailure(account *AccountFields, failure *StreamFailure, opts StreamOptions, now float64) {
	decision := failure.Decision
	if decision == nil {
		decision = classify.DecisionForCode(failure.Code)
	}
	if decision == nil {
		account.LastError = clip(failure.Message, 200)
		return
	}
	retryAfter := 0.0
	if failure.RetryAfter != nil {
		retryAfter = *failure.RetryAfter
	}
	view := FailureDecisionView{
		Action: string(decision.Action), Code: decision.Code,
		PlatformCode: decision.PlatformCode,
	}
	if decision.CooldownSeconds != nil {
		view.CooldownSeconds = *decision.CooldownSeconds
	}
	account.NoteFailure(view, failure.Message, opts.Model, retryAfter, failure.ResetAt, now, opts.StateDir)
}

// applyGuardsTo pushes the guard table onto one account (nil clears).
func applyGuardsTo(account *AccountFields, limits AccountLimitsView, platform string) {
	if limits == nil {
		account.ReserveCredits = 0
		account.NewSessionThreshold = 0
		account.Precheck = false
		account.MinEstimateCredits = 0
		account.BalanceStaleHours = 0
		return
	}
	reserve := float64(limits.ReserveCredits(platform))
	if account.ReserveCreditsOverride != nil {
		reserve = *account.ReserveCreditsOverride
	}
	account.ReserveCredits = reserve
	account.NewSessionThreshold = float64(limits.NewSessionThreshold(platform))
	account.Precheck = limits.PrecheckEnabled(platform)
	account.MinEstimateCredits = float64(limits.MinEstimateCredits(platform))
	account.BalanceStaleHours = limits.BalanceStaleHours(platform)
}

// SlotTable is the per-account in-flight ceiling (legacy _slots semaphores).
type SlotTable struct {
	mu    sync.Mutex
	sizes map[string]chan struct{}
	limit int
}

// NewSlotTable builds a ceiling table: 0 means unlimited.
func NewSlotTable(limit int) *SlotTable {
	return &SlotTable{sizes: map[string]chan struct{}{}, limit: limit}
}

func (t *SlotTable) slotFor(uid string) chan struct{} {
	if t.limit <= 0 {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	slot, ok := t.sizes[uid]
	if !ok {
		slot = make(chan struct{}, t.limit)
		t.sizes[uid] = slot
	}
	return slot
}

// Acquire takes the RPM window slot and the concurrency slot for one
// account; (worked, ok) where ok=false means this account is full and the
// caller rotates to the next one.
func (t *SlotTable) Acquire(account *AccountFields, queueTimeout float64, sleep func(float64), nowFn func() float64) (bool, bool) {
	return t.acquire(account, queueTimeout, sleep, nowFn)
}

// Release frees one concurrency slot; over-release is a no-op.
func (t *SlotTable) Release(uid string) { t.release(uid) }

// acquire takes the RPM window slot and the concurrency slot; false means
// this account is full and the caller rotates to the next one.
func (t *SlotTable) acquire(account *AccountFields, queueTimeout float64, sleep func(float64), nowFn func() float64) (bool, bool) {
	if queueTimeout <= 0 {
		queueTimeout = QueueTimeoutDefault
	}
	if !rpmGate(account, WorkbuddyRPM, queueTimeout, sleep, nowFn) {
		return false, false
	}
	slot := t.slotFor(account.UID)
	if slot == nil {
		return true, true
	}
	select {
	case slot <- struct{}{}:
		return true, true
	default:
		// No asyncio queue in the synchronous form: a full slot rotates at
		// once instead of waiting out the queue budget.
		return false, false
	}
}

func (t *SlotTable) release(uid string) {
	t.mu.Lock()
	slot, ok := t.sizes[uid]
	t.mu.Unlock()
	if !ok {
		return
	}
	select {
	case <-slot:
	default:
	}
}

// rpmGate is the legacy _rpm_gate: keep one account under its per-minute
// budget; true means admitted (a stamp is recorded), false means the wait
// would exceed the budget so the caller rotates instead of sleeping.
func rpmGate(account *AccountFields, limit int, budget float64, sleep func(float64), nowFn func() float64) bool {
	if limit <= 0 {
		return true
	}
	if account.RequestTimes == nil {
		account.RequestTimes = []float64{}
	}
	deadline := nowFn() + budget
	for {
		now := nowFn()
		window := []float64{}
		for _, stamp := range account.RequestTimes {
			if now-stamp < 60.0 {
				window = append(window, stamp)
			}
		}
		if len(window) < limit {
			window = append(window, now)
			account.RequestTimes = window
			return true
		}
		wait := 60.0 - (now - window[0]) + 0.05
		if nowFn()+wait > deadline {
			return false
		}
		if sleep == nil {
			// No sleeper (tests): re-checking the same clock would spin, so
			// the budget is spent immediately.
			return false
		}
		if wait < 5.0 {
			sleep(wait)
		} else {
			sleep(5.0)
		}
	}
}
