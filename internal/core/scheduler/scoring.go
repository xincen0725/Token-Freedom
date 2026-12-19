package scheduler

import (
	"fmt"
	"math"
	"math/rand"
	"sort"
	"time"
)

// Coefficients are fixed from legacy M3-03; recalibrated once real traffic
// exists.
const (
	IdleBonusMax        = 0.5
	IdleFullSeconds     = 3600.0
	ExpiryBonusMax      = 0.3
	ExpiryWindowSeconds = 24 * 3600.0
	InflightPenaltyMax  = 0.5
	DefaultFloor        = 0.2
	DefaultTopN         = 3
)

// ScoreInput is the account view the scorer needs. The schema mirrors the
// legacy Account fields used by scoring; the full account store lives
// elsewhere (out of scheduler scope).
type ScoreInput struct {
	AccountID           string
	QuotaRemainingRatio float64
	Weight              float64
	HealthScore         float64
	LastUsedAt          *time.Time
	QuotaResetAt        *time.Time
	MaxInflight         int
}

// ScoreFactors decomposes one score into its reviewable parts.
type ScoreFactors struct {
	Quota    float64
	Idle     float64
	Success  float64
	Expiry   float64
	Inflight float64
}

func (f ScoreFactors) Total() float64 {
	return f.Quota + f.Idle + f.Success + f.Expiry - f.Inflight
}

// ScoredAccount is one account plus its factors and human-checkable reasons.
type ScoredAccount struct {
	AccountID string
	Factors   ScoreFactors
	Reasons   []string
	Fallback  bool
	input     ScoreInput
}

func (s ScoredAccount) Score() float64 { return s.Factors.Total() }

// Account returns the input the score was computed from.
func (s ScoredAccount) Account() ScoreInput { return s.input }

// AccountScorer scores accounts for pool selection and picks Top-N weighted
// random to avoid thundering herds, falling back to the best candidate when
// everything is below the floor.
type AccountScorer struct {
	IdleBonusMax        float64
	IdleFullSeconds     float64
	ExpiryBonusMax      float64
	ExpiryWindowSeconds float64
	InflightPenaltyMax  float64
	Floor               float64
	TopN                int
	rng                 *rand.Rand
}

func NewAccountScorer(rng *rand.Rand) *AccountScorer {
	topN := DefaultTopN
	if topN < 1 {
		topN = 1
	}
	if rng == nil {
		rng = rand.New(rand.NewSource(time.Now().UnixNano()))
	}
	return &AccountScorer{
		IdleBonusMax: IdleBonusMax, IdleFullSeconds: IdleFullSeconds,
		ExpiryBonusMax: ExpiryBonusMax, ExpiryWindowSeconds: ExpiryWindowSeconds,
		InflightPenaltyMax: InflightPenaltyMax, Floor: DefaultFloor, TopN: topN,
		rng: rng,
	}
}

func (s *AccountScorer) Score(account ScoreInput, now time.Time, inflight int) ScoredAccount {
	reasons := []string{}

	quota := account.QuotaRemainingRatio * account.Weight
	reasons = append(reasons, fmt.Sprintf(
		"quota=%.6f（剩余额度 %.0f%% × 手动权重 %g）",
		quota, account.QuotaRemainingRatio*100, account.Weight))

	var idle float64
	if account.LastUsedAt == nil {
		idle = s.IdleBonusMax
		reasons = append(reasons, fmt.Sprintf(
			"idle=%.6f（从未使用，按完全闲置计，上限 %g）", idle, s.IdleBonusMax))
	} else {
		idleSeconds := now.Sub(*account.LastUsedAt).Seconds()
		if idleSeconds < 0 {
			idleSeconds = 0
		}
		ratio := math.Min(1.0, idleSeconds/s.IdleFullSeconds)
		idle = ratio * s.IdleBonusMax
		reasons = append(reasons, fmt.Sprintf(
			"idle=%.6f（闲置 %.0fs / %.0fs，上限 %g）",
			idle, idleSeconds, s.IdleFullSeconds, s.IdleBonusMax))
	}

	success := account.HealthScore
	reasons = append(reasons, fmt.Sprintf("success=%.6f（health_score）", success))

	expiry := 0.0
	if account.QuotaResetAt == nil {
		reasons = append(reasons, "expiry=0.000000（未设置额度刷新时间）")
	} else {
		remaining := account.QuotaResetAt.Sub(now).Seconds()
		if remaining > 0 && remaining <= s.ExpiryWindowSeconds {
			ratio := 1.0 - remaining/s.ExpiryWindowSeconds
			expiry = ratio * s.ExpiryBonusMax
			reasons = append(reasons, fmt.Sprintf(
				"expiry=%.6f（距额度刷新 %.1fh，窗口 %.0fh，上限 %g）",
				expiry, remaining/3600, s.ExpiryWindowSeconds/3600, s.ExpiryBonusMax))
		} else {
			reasons = append(reasons, fmt.Sprintf(
				"expiry=0.000000（额度刷新 %.1fh 后，不在窗口内）", remaining/3600))
		}
	}

	denominator := account.MaxInflight
	if denominator < 1 {
		denominator = 1
	}
	ratio := math.Min(1.0, float64(inflight)/float64(denominator))
	penalty := ratio * s.InflightPenaltyMax
	reasons = append(reasons, fmt.Sprintf(
		"inflight=-%.6f（在途 %d/%d，上限 %g）",
		penalty, inflight, account.MaxInflight, s.InflightPenaltyMax))

	factors := ScoreFactors{Quota: quota, Idle: idle, Success: success, Expiry: expiry, Inflight: penalty}
	reasons = append(reasons, fmt.Sprintf("total=%.6f", factors.Total()))
	return ScoredAccount{AccountID: account.AccountID, Factors: factors, Reasons: reasons, input: account}
}

// Rank scores every account and sorts by total, descending.
func (s *AccountScorer) Rank(accounts []ScoreInput, inflightOf func(string) int, now time.Time) []ScoredAccount {
	if inflightOf == nil {
		inflightOf = func(string) int { return 0 }
	}
	scored := make([]ScoredAccount, 0, len(accounts))
	for _, a := range accounts {
		scored = append(scored, s.Score(a, now, inflightOf(a.AccountID)))
	}
	sort.SliceStable(scored, func(i, j int) bool { return scored[i].Score() > scored[j].Score() })
	return scored
}

// Pick runs Top-N weighted random over the ranked list with a best-effort
// fallback when everything is below the floor.
func (s *AccountScorer) Pick(accounts []ScoreInput, inflightOf func(string) int, now time.Time) *ScoredAccount {
	ranked := s.Rank(accounts, inflightOf, now)
	if len(ranked) == 0 {
		return nil
	}
	top := ranked
	if len(top) > s.TopN {
		top = top[:s.TopN]
	}
	if top[0].Score() < s.Floor {
		best := ranked[0]
		reasons := append(append([]string{}, best.Reasons...),
			fmt.Sprintf("fallback=是（全部候选低于保底 %g，取最高分）", s.Floor))
		out := best
		out.Reasons = reasons
		out.Fallback = true
		return &out
	}
	weights := make([]float64, len(top))
	total := 0.0
	for i, item := range top {
		w := item.Score()
		if w < 1e-6 {
			w = 1e-6
		}
		weights[i] = w
		total += w
	}
	roll := s.rng.Float64() * total
	for i, w := range weights {
		roll -= w
		if roll < 0 {
			chosen := top[i]
			reasons := append(append([]string{}, chosen.Reasons...),
				fmt.Sprintf("picked=是（Top-%d 加权随机，权重=分数）", s.TopN))
			chosen.Reasons = reasons
			return &chosen
		}
	}
	chosen := top[len(top)-1]
	reasons := append(append([]string{}, chosen.Reasons...),
		fmt.Sprintf("picked=是（Top-%d 加权随机，权重=分数）", s.TopN))
	chosen.Reasons = reasons
	return &chosen
}
