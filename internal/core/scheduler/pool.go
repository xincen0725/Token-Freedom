package scheduler

import (
	"time"
)

// Account is the pool-facing view of an account record. Legacy scheduler kept
// the full SQLite model here; the Go core uses this struct and the store is
// an interface (below) so the scheduler has no persistence wiring.
type Account struct {
	Platform            string
	Realm               string
	AccountID           string
	Label               string
	Enabled             bool
	CredentialRef       string
	Fingerprint         string
	EgressID            string
	HealthScore         float64
	RPM                 int
	MaxInflight         int
	Weight              float64
	QuotaRemainingRatio float64
	QuotaResetAt        *time.Time
	LastUsedAt          *time.Time
	CooldownUntil       *time.Time
	CreatedAt           *time.Time
	UpdatedAt           *time.Time
}

// PoolSelection is one select() verdict.
type PoolSelection struct {
	AccountID string
	Reason    string
}

// AccountStore is the minimal read-only store surface AccountPool needs.
type AccountStore interface {
	List(platform, realm string, enabledOnly bool) []Account
}

// IsCooling reports whether the account's cooldown is still in the future.
func IsCooling(account Account, now time.Time) bool {
	if account.CooldownUntil == nil {
		return false
	}
	return account.CooldownUntil.After(now)
}

// AccountPool selects accounts: enabled, not cooling, lease available, rate
// slot available. With a session key the conversation's warm accounts come
// first (affinity) and the scorer orders the cold tail.
type AccountPool struct {
	store      AccountStore
	limiter    *SlidingWindowLimiter
	leases     *LeaseManager
	cooldown   CooldownPolicy
	scorer     *AccountScorer
	nowFn      func() time.Time
	affinity   *SessionAffinity
	sessionTTL float64
}

func NewAccountPool(store AccountStore, limiter *SlidingWindowLimiter, leases *LeaseManager,
	policy CooldownPolicy, scorer *AccountScorer, nowFn func() time.Time,
	windowSeconds float64, affinity *SessionAffinity, sessionTTLSeconds float64) *AccountPool {
	if limiter == nil {
		limiter, _ = NewSlidingWindowLimiter(windowSeconds, nil)
	}
	if leases == nil {
		leases = NewLeaseManager()
	}
	if scorer == nil {
		scorer = NewAccountScorer(nil)
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	if affinity == nil {
		affinity = NewSessionAffinity(sessionTTLSeconds, 5000, 3, nil)
	}
	return &AccountPool{store: store, limiter: limiter, leases: leases, cooldown: policy,
		scorer: scorer, nowFn: nowFn, affinity: affinity, sessionTTL: sessionTTLSeconds}
}

func (p *AccountPool) CooldownPolicy() CooldownPolicy { return p.cooldown }
func (p *AccountPool) Scorer() *AccountScorer         { return p.scorer }
func (p *AccountPool) Affinity() *SessionAffinity     { return p.affinity }

// Select picks one account for (platform, realm, model, sessionKey).
func (p *AccountPool) Select(platform, realm, model, sessionKey string) PoolSelection {
	accounts := p.store.List(platform, realm, true)
	if len(accounts) == 0 {
		return PoolSelection{Reason: "no_account"}
	}
	now := p.nowFn()
	eligible := make([]Account, 0, len(accounts))
	for _, a := range accounts {
		if !IsCooling(a, now) {
			eligible = append(eligible, a)
		}
	}
	if len(eligible) == 0 {
		return PoolSelection{Reason: "all_cooling"}
	}
	key := AffinityKey(platform, realm, sessionKey)
	candidates := p.orderCandidates(eligible, key, now)

	rateLimited, inflight := 0, 0
	for len(candidates) > 0 {
		account := candidates[0]
		candidates = candidates[1:]
		if !p.leases.Available(account.AccountID, account.MaxInflight) {
			inflight++
			continue
		}
		if !p.limiter.TryAcquire(account.AccountID, account.RPM, nil) {
			rateLimited++
			continue
		}
		if !p.leases.Acquire(account.AccountID, account.MaxInflight) {
			p.limiter.Refund(account.AccountID)
			inflight++
			continue
		}
		if key != "" {
			p.affinity.Bind(key, account.AccountID)
		}
		return PoolSelection{AccountID: account.AccountID, Reason: "selected"}
	}
	switch {
	case rateLimited > 0 && inflight == 0:
		return PoolSelection{Reason: "all_rate_limited"}
	case inflight > 0 && rateLimited == 0:
		return PoolSelection{Reason: "all_inflight"}
	default:
		return PoolSelection{Reason: "no_capacity"}
	}
}

// orderCandidates mirrors legacy _order_candidates: without a key the scorer
// decides; with a key the warm accounts come first (most recent first) and
// the scorer orders the cold tail.
func (p *AccountPool) orderCandidates(eligible []Account, key string, now time.Time) []Account {
	if key == "" {
		picked := p.scorer.Pick(toScoreInputs(eligible), p.inflightOf(), now)
		if picked == nil {
			return eligible
		}
		head := []Account{}
		rest := []Account{}
		for _, a := range eligible {
			if a.AccountID == picked.AccountID {
				head = append(head, a)
			} else {
				rest = append(rest, a)
			}
		}
		return append(head, rest...)
	}
	byID := map[string]Account{}
	for _, a := range eligible {
		byID[a.AccountID] = a
	}
	warm := []Account{}
	for _, id := range p.affinity.Recent(key) {
		if a, ok := byID[id]; ok {
			warm = append(warm, a)
			delete(byID, id)
		}
	}
	rest := make([]Account, 0, len(byID))
	for _, a := range byID {
		rest = append(rest, a)
	}
	if len(rest) > 0 {
		ranked := p.scorer.Rank(toScoreInputs(rest), p.inflightOf(), now)
		rest = rest[:0]
		for _, item := range ranked {
			for _, a := range byID {
				if a.AccountID == item.AccountID {
					rest = append(rest, a)
					break
				}
			}
		}
	}
	return append(warm, rest...)
}

func toScoreInputs(accounts []Account) []ScoreInput {
	out := make([]ScoreInput, 0, len(accounts))
	for _, a := range accounts {
		out = append(out, ScoreInput{
			AccountID: a.AccountID, QuotaRemainingRatio: a.QuotaRemainingRatio,
			Weight: a.Weight, HealthScore: a.HealthScore,
			LastUsedAt: a.LastUsedAt, QuotaResetAt: a.QuotaResetAt,
			MaxInflight: a.MaxInflight,
		})
	}
	return out
}

func (p *AccountPool) inflightOf() func(string) int {
	return p.leases.Inflight
}

func (p *AccountPool) Release(accountID string) { p.leases.Release(accountID) }

// Demote drops one account from a conversation after a failed turn.
func (p *AccountPool) Demote(platform, realm, sessionKey, accountID string) {
	key := AffinityKey(platform, realm, sessionKey)
	p.affinity.Demote(key, &accountID)
}
