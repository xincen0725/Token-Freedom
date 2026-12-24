// Package workbuddy — P8 public stream slice: one turn across the account
// pool, the synchronous port of legacy stream() (workbuddy_native.py lines
// 3081-3247).
//
// This is the layer that wires the already-ported pieces together:
//
//   - affinity: the client's session key wins; when none was named the key
//     is derived from the message head (affinitykey.ResolveKey), and the
//     carried (old,new) pair bridges the one head change at turn 2;
//   - one attempt per candidate: StreamOnAccount does the rescue ladder and
//     the single refresh, and is turned into a StreamFailure by
//     streamFailureOf so the rotation rules read one decision shape;
//   - after a served turn the model cap is cleared, the conversation is
//     bound to the account that served it (only a served turn binds, and
//     the failed account is demoted, not unbound), and the daily-rollup
//     cache is marked stale so the next pick re-reads today's spend.
//
// The legacy loop is an async generator; Go has none, so the caller passes
// the emit sink and gets the events as they are produced. The legacy
// `finally` block (release the credit hold and the slot) is RunTurn's job
// and is already there.
package workbuddy

import (
	"time"

	"github.com/xincen0725/token-freedom/internal/core/affinitykey"
	"github.com/xincen0725/token-freedom/internal/core/classify"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// StreamPublicOptions are the per-turn inputs of the pool-facing stream.
type StreamPublicOptions struct {
	Platform     string
	Realm        string
	SessionKey   string
	Model        string
	Free         bool
	TokenLimit   int
	CreditLimit  int
	WindowDays   float64
	ShareWindow  float64
	StateDir     string
	Held         *HeldCredits
	Cost         float64
	Estimate     func() float64
	Now          func() float64
	Sleep        func(float64)
	Limits       AccountLimitsView
	Picker       *Picker
	Share        *ShareCounter
	Slots        int
	SlotTable    *SlotTable
	QueueTimeout float64
	// Rollup feeds the daily guards from the usage ledger; nil leaves them
	// at zero (a gateway without a ledger directory).
	Rollup *DayRollupCache
	// Location is the zone whose midnight starts "today"; nil = time.Local.
	Location *time.Location
	// Pinned is an explicit account the caller demanded: no rotation.
	Pinned *AccountFields
	// Once tunes every StreamOnce call this turn makes (body options,
	// timeout budget, headers override for tests).
	Once StreamOnceOptions
	// PromptMode is the operator prompt mode ("replace" opts out of the
	// rescue ladder).
	PromptMode string
	// Cache is the rescue stage cache; nil builds a throwaway one.
	Cache *RescueStageCache
	// Refresh is the one token refresh the 401 branch runs; nil fails as
	// auth_expired. The account table is live: a successful refresh lands
	// on the caller's account.
	Refresh func(*AccountFields) bool
	// Tools and System feed the rescue fingerprint (Tools is the request's
	// tool list, System the pre-sanitise system text).
	Tools  any
	System string
}

// StreamFailureOf turns one account's StreamOnceError into the rotation
// decision shape. It is exported so the service layer and tests read the
// same fields the turn loop acts on.
func StreamFailureOf(err *StreamOnceError) *StreamFailure {
	if err == nil {
		return nil
	}
	failure := &StreamFailure{
		Code: err.Code, Message: err.Message, Status: err.Status,
		Decision: err.Decision, RetryAfter: err.RetryAfter, ResetAt: err.ResetAt,
	}
	if failure.Decision == nil {
		if err.Code == "channel_blocked" {
			failure.Decision = channelBlockedDecision()
		} else if decision := classify.DecisionForCode(err.Code); decision != nil {
			failure.Decision = decision
		}
	}
	return failure
}

// StreamTurn serves one turn across the pool: the legacy stream().
//
// The legacy generator yields events; here the emit sink receives them. A
// non-nil error is what the caller surfaces (a *StreamFailure, *ErrNoCapacity
// or *ErrPoolBusy); status 0 means the turn finished.
func StreamTurn(
	accounts []AccountFields,
	request contracts.CanonicalRequest,
	opts StreamPublicOptions,
	emit func(contracts.CanonicalEvent) error,
	transport ChatTransport,
) error {
	key := request.SessionKey()
	if key == "" {
		key = opts.SessionKey
	}
	messages := canonicalMessagesAsAny(request.Messages)
	affinity := affinitykey.ResolveKey(messages, key, -1)
	carriedOld, carriedNew := affinitykey.CarriedKey(messages)
	model := request.Model
	if model == "" {
		model = opts.Model
	}
	once := opts.Once
	once.Body.Realm = opts.Realm
	if opts.PromptMode != "" {
		once.Body.PromptMode = opts.PromptMode
	}

	streamOpts := StreamOptions{
		Platform: opts.Platform, Realm: opts.Realm,
		SessionKey: key, AffinityKey: affinity, Model: model,
		Pinned: opts.Pinned, Free: opts.Free,
		TokenLimit: opts.TokenLimit, CreditLimit: opts.CreditLimit,
		WindowDays: opts.WindowDays, ShareWindow: opts.ShareWindow,
		StateDir: opts.StateDir, Held: opts.Held, Cost: opts.Cost, Estimate: opts.Estimate,
		Now: opts.Now, Sleep: opts.Sleep, Limits: opts.Limits,
		Picker: opts.Picker, Share: opts.Share, Slots: opts.Slots,
		SlotTable: opts.SlotTable, QueueTimeout: opts.QueueTimeout,
		CarriedOldKey: carriedOld, CarriedNewKey: carriedNew,
		Rollup: opts.Rollup, Location: opts.Location,
	}
	attempt := func(account *AccountFields, sink func(contracts.CanonicalEvent) error) (bool, *StreamFailure) {
		emitted := false
		wrapped := func(event contracts.CanonicalEvent) error {
			emitted = true
			return sink(event)
		}
		onAccount := StreamOnAccountOptions{
			Once: once, PromptMode: opts.PromptMode, Cache: opts.Cache,
			Refresh: opts.Refresh, Now: opts.Now,
			Tools: opts.Tools, System: opts.System,
		}
		if onAccount.Now == nil {
			onAccount.Now = opts.Now
		}
		events, err := StreamOnAccount(request, account, onAccount, transport)
		if err != nil {
			return emitted, StreamFailureOf(err)
		}
		for _, event := range events {
			if sinkErr := wrapped(event); sinkErr != nil {
				return true, &StreamFailure{Code: "sink_error", Message: sinkErr.Error()}
			}
		}
		return emitted, nil
	}
	return RunTurn(accounts, streamOpts, attempt, emit)
}

// canonicalMessagesAsAny renders the canonical messages into the loose row
// shape affinitykey hashes: the same role/content pairs the OpenAI body
// builder starts from, before sanitising. Text rows only: a message with no
// text is skipped by the key derivation on its own.
func canonicalMessagesAsAny(messages []contracts.Message) []any {
	rows := make([]any, 0, len(messages))
	for _, message := range messages {
		row := map[string]any{"role": string(message.Role), "content": message.Text()}
		rows = append(rows, row)
	}
	return rows
}
