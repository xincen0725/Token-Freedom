// Package workbuddy — P8 picker slice: the candidate order and account
// selection (legacy providers/workbuddy_native.py _candidates/_pick lines
// 1983-2073 and 2335-2344, _apply_guards 2079-2131, _expiring_order
// 2282-2333).
package workbuddy

import (
	"hash/crc32"
	"sync"

	"github.com/xincen0725/token-freedom/internal/core/guards"
	"github.com/xincen0725/token-freedom/internal/core/scheduler"
)

// Picker holds the rotation cursor that spreads unnamed requests across the
// pool. It is a type rather than a package global so tests can run in
// parallel; the cursor is only consulted when no session key is given.
type Picker struct {
	mu       sync.Mutex
	cursor   int
	affinity *scheduler.SessionAffinity
	share    *scheduler.ShareCap
}

// NewPicker builds a picker with its own affinity table and share cap.
func NewPicker() *Picker {
	return &Picker{
		affinity: scheduler.NewSessionAffinity(1800, 5000, 3, nil),
		share:    scheduler.NewShareCap(60),
	}
}

// CandidateOptions are the per-request inputs the selection reads.
type CandidateOptions struct {
	Platform   string
	Realm      string
	SessionKey string
	Model      string
	Exclude    map[string]bool
	// Free says whether the requested model costs no credits on this realm;
	// the credit floor and credit daily cap only apply to paid models.
	Free        bool
	TokenLimit  int
	CreditLimit int
	// WindowDays and ShareCapPercent reorder by expiry when window > 0.
	WindowDays      float64
	ShareCapPercent float64
	// Cost is the estimated credit cost of one turn on the requested model
	// (zero for a free model).
	Cost float64
}

// ApplyGuards pushes the operator's guards onto one account before a pick
// (legacy _apply_guards lines 2079-2131).
//
// Read per pick rather than cached: the console saves without a restart,
// and a guard that only takes effect after a bounce is a guard the operator
// will conclude does not work.
//
// A per-account override wins over the platform floor. nil means inherit,
// so the platform number is the fallback rather than the default — 0 is a
// real instruction ("drain this one") and must not be read as "unset".
func ApplyGuards(account *AccountFields, limits *guards.AccountLimits, platform string) {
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

// AccountFaceOf builds the guard-facing view of one account.
func AccountFaceOf(account AccountFields, now float64) AccountFace {
	face := AccountFace{
		UID:                 account.UID,
		DisabledReason:      account.DisabledReason,
		Enabled:             account.Enabled,
		AccessToken:         account.AccessToken,
		Domain:              account.Domain,
		ExpiresAt:           account.ExpiresAt,
		CooldownUntil:       account.CooldownUntil,
		QuotaKnown:          account.QuotaKnown,
		QuotaRemaining:      account.QuotaRemaining,
		ReserveCredits:      account.ReserveCredits,
		NewSessionThreshold: account.NewSessionThreshold,
		Precheck:            account.Precheck,
		BalanceStaleHours:   account.BalanceStaleHours,
		QuotaCheckedAt:      account.QuotaCheckedAt,
		DayTokens:           account.DayTokens,
		DayCredits:          account.DayCredits,
	}
	return face
}

// blockedByGuards reports why this request is forbidden on this account, or
// "". The free/paid split is the point: a credit floor exists to stop the
// balance from being drained, and a free model drains nothing, so the floor
// must not apply to it. Token caps are different — a free model still burns
// the account's daily token allowance and the upstream's rate window.
func blockedByGuards(account AccountFields, opts CandidateOptions, now, cost, held float64, sessionBound bool) string {
	face := AccountFaceOf(account, now)
	if reason := face.BlocksModel(opts.Free, opts.TokenLimit, opts.CreditLimit); reason != "" {
		return reason
	}
	return CreditBlocks(face, opts.Free, sessionBound, cost, held)
}

// Candidates is the legacy _candidates: ready accounts in the order this
// request should try them.
//
// With a session key the list starts at the account that key hashes to, so
// a conversation keeps its account while it stays healthy and simply walks
// to the next one when it does not. Without a key the list starts at a
// rotating cursor: spreading beats always starting on accounts[0], which is
// what turned a multi-account pool into one hot account.
//
// Cooled, disabled and excluded accounts never appear; the caller gets an
// empty list and decides whether that is "queue" or "no capacity".
func (p *Picker) Candidates(accounts []AccountFields, opts CandidateOptions, now float64) []AccountFields {
	skip := opts.Exclude
	bound := map[string]bool{}
	if opts.SessionKey != "" && p.affinity != nil {
		key := scheduler.AffinityKey(opts.Platform, opts.Realm, opts.SessionKey)
		for _, uid := range p.affinity.Recent(key) {
			bound[uid] = true
		}
	}
	usable := []AccountFields{}
	for _, account := range accounts {
		if skip[account.UID] {
			continue
		}
		if account.DisabledReason != "" || !account.Enabled || account.AccessToken == "" || account.Domain == "" {
			continue
		}
		if account.ExpiresAt != 0 && account.ExpiresAt <= now {
			continue
		}
		if account.CooldownUntil > 0 && account.CooldownUntil > now {
			continue
		}
		if account.QuotaKnown && account.QuotaRemaining <= 0 {
			continue
		}
		if account.ModelExhausted(opts.Model, now) {
			continue
		}
		if blockedByGuards(account, opts, now, opts.Cost, 0, bound[account.UID]) != "" {
			continue
		}
		usable = append(usable, account)
	}
	if len(usable) == 0 {
		return []AccountFields{}
	}
	reorder := func(rows []AccountFields) []AccountFields {
		return scheduler.ExpiringOrderBy(
			rows,
			func(a AccountFields) string { return a.UID },
			func(a AccountFields) []map[string]any {
				return creditPacksOf(a.CreditPacks)
			},
			opts.WindowDays, opts.ShareCapPercent, now, p.share,
		)
	}
	if opts.SessionKey != "" {
		// Session stickiness outranks every preference: a conversation pinned
		// to an account stays there, because re-ranking mid-thread would move
		// it and lose the upstream's prompt cache. The expiring layer only
		// decides new picks.
		key := scheduler.AffinityKey(opts.Platform, opts.Realm, opts.SessionKey)
		recent := p.affinity.Recent(key)
		warm := []AccountFields{}
		remaining := map[string]AccountFields{}
		for _, account := range usable {
			remaining[account.UID] = account
		}
		for _, uid := range recent {
			if account, ok := remaining[uid]; ok {
				warm = append(warm, account)
				delete(remaining, uid)
			}
		}
		rest := []AccountFields{}
		for _, account := range usable {
			if _, still := remaining[account.UID]; still {
				rest = append(rest, account)
			}
		}
		rest = reorder(rest)
		if len(rest) > 0 && len(warm) == 0 {
			// No binding yet: a deterministic seat, not the rotating cursor —
			// a cursor would move the opening turns of one conversation across
			// accounts before anything could bind.
			seat := int(crc32.ChecksumIEEE([]byte(key))) % len(rest)
			rest = append(rest[seat:], rest[:seat]...)
		}
		return append(warm, rest...)
	}
	ordered := reorder(usable)
	p.mu.Lock()
	start := p.cursor % len(ordered)
	p.cursor++
	p.mu.Unlock()
	return append(ordered[start:], ordered[:start]...)
}

// Pick is the first candidate, kept for callers that only need one account.
func (p *Picker) Pick(accounts []AccountFields, opts CandidateOptions, now float64) *AccountFields {
	candidates := p.Candidates(accounts, opts, now)
	if len(candidates) == 0 {
		return nil
	}
	first := candidates[0]
	return &first
}

// BindSession records that a turn was served by this account so the next
// turn with the same session key prefers it.
func (p *Picker) BindSession(platform, realm, sessionKey, uid string) {
	if p == nil || p.affinity == nil || sessionKey == "" || uid == "" {
		return
	}
	p.affinity.Bind(scheduler.AffinityKey(platform, realm, sessionKey), uid)
}

// creditPacksOf adapts our typed credit packs to the scheduler's loose map
// shape.
func creditPacksOf(packs []CreditPack) []map[string]any {
	if packs == nil {
		return nil
	}
	out := make([]map[string]any, 0, len(packs))
	for _, pack := range packs {
		out = append(out, map[string]any{
			"expire_at": pack.ExpireAt, "remain": pack.Remain, "status": pack.Status,
		})
	}
	return out
}
