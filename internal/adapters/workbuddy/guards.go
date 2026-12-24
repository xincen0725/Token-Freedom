// Package workbuddy — P7 guards slice: the credit-protection rules and
// the three-state reserve override (legacy providers/workbuddy_native.py
// lines 2133-2245, workbuddy_state.py set_reserve_override).
package workbuddy

import (
	"encoding/json"
	"os"
	"strconv"
	"sync"
	"time"
)

// LedgerRow is one usage row from the shared ledger.
type LedgerRow struct {
	Platform    string
	Account     string
	Model       string
	TotalTokens int
	Credit      float64
}

// HeldCredits is the per-account in-flight reserve, thread-safe.
type HeldCredits struct {
	mu   sync.Mutex
	held map[string]float64
	once sync.Once
}

func (h *HeldCredits) init() {
	h.once.Do(func() { h.held = map[string]float64{} })
}

// Held reports how many credits this account has reserved in flight.
func (h *HeldCredits) Held(uid string) float64 {
	h.init()
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.held[uid]
}

// Hold reserves amount for this account; non-positive amounts are no-ops.
func (h *HeldCredits) Hold(uid string, amount float64) {
	if amount <= 0 {
		return
	}
	h.init()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.held[uid] += amount
}

// Release refunds amount; a balance at or below zero drops the entry.
func (h *HeldCredits) Release(uid string, amount float64) {
	if amount <= 0 {
		return
	}
	h.init()
	h.mu.Lock()
	defer h.mu.Unlock()
	left := h.held[uid] - amount
	if left <= 1e-9 {
		delete(h.held, uid)
	} else {
		h.held[uid] = left
	}
}

// AccountFace is the guard-facing view of one account.
type AccountFace struct {
	UID                 string
	DisabledReason      string
	Enabled             bool
	AccessToken         string
	Domain              string
	ExpiresAt           float64
	CooldownUntil       float64
	QuotaKnown          bool
	QuotaRemaining      float64
	ReserveCredits      float64
	NewSessionThreshold float64
	Precheck            bool
	BalanceStaleHours   int
	QuotaCheckedAt      float64
	DayTokens           int
	DayCredits          float64
}

// Ready ports the legacy `ready` property: may this account serve ANY
// request. It says nothing about floors or daily caps — those protect a
// paid model's spend, and a free model spends nothing.
func (a AccountFace) Ready() bool {
	return a.ReadyAt(float64(timeNowSeconds()))
}

// ReadyAt is Ready at an explicit wall-clock instant (tests, and the
// picker; the cooldown is compared against the same clock).
func (a AccountFace) ReadyAt(now float64) bool {
	if a.DisabledReason != "" || !a.Enabled || a.AccessToken == "" || a.Domain == "" {
		return false
	}
	if a.ExpiresAt != 0 && a.ExpiresAt <= now {
		return false
	}
	if a.CooldownUntil > 0 && a.CooldownUntil > now {
		return false
	}
	// A balance the meter already reported as empty is a wall this
	// request would hit for certain.
	if a.QuotaKnown && a.QuotaRemaining <= 0 {
		return false
	}
	return true
}

func timeNowSeconds() float64 {
	return float64(time.Now().UnixNano()) / 1e9
}

// BlocksModel ports blocks_model: why the guards forbid THIS request on
// this account; "" = go. The free/paid split is the point: a credit
// floor exists to stop the balance draining, and a free model drains
// nothing, so the floor must not apply to it. Token caps are different:
// a free model still burns the daily token allowance and the upstream's
// rate window.
func (a AccountFace) BlocksModel(free bool, tokenLimit, creditLimit int) string {
	if !free {
		if a.ReserveCredits > 0 && a.QuotaKnown && a.QuotaRemaining <= a.ReserveCredits {
			return "余额 " + formatG(a.QuotaRemaining) + " ≤ 保留积分 " +
				formatG(a.ReserveCredits) + "（限免模型不受此限）"
		}
		if creditLimit > 0 && a.DayCredits >= float64(creditLimit) {
			return "今日积分已达 " + formatG(a.DayCredits) + " / " + itoaW(creditLimit)
		}
	}
	if tokenLimit > 0 && a.DayTokens >= tokenLimit {
		return "今日 token 已达 " + withThousands(a.DayTokens) + " / " + withThousands(tokenLimit)
	}
	return ""
}

func withThousands(value int) string {
	return strconv.Itoa(value)
}

// creditBlocks ports _credit_blocks: why the credit-protection rules
// forbid this paid request, or "". The four rules (all off at 0) run in
// the order that matters: staleness, new-session threshold, precheck,
// and the plain reserve floor lives in BlocksModel.
func creditBlocks(
	account AccountFace,
	free, sessionBound bool,
	cost float64,
	held float64,
) string {
	if free {
		return ""
	}
	if account.BalanceStaleHours > 0 {
		updated := account.QuotaCheckedAt
		if updated <= 0 || timeNowSeconds()-updated > float64(account.BalanceStaleHours)*3600 {
			return "余额读数已过期（超过 " + itoaW(account.BalanceStaleHours) + " 小时），暂停付费派发"
		}
	}
	if !account.QuotaKnown {
		// Unknown balance cannot prove it clears any floor above zero.
		if account.NewSessionThreshold > 0 || account.Precheck {
			return "余额未知，暂停付费派发"
		}
		return ""
	}
	available := account.QuotaRemaining - held
	if account.NewSessionThreshold > 0 && !sessionBound &&
		available <= account.NewSessionThreshold {
		return "可用余额 " + formatG(available) + " ≤ 新会话阈值 " +
			formatG(account.NewSessionThreshold) + "，仅已有会话可继续"
	}
	if account.Precheck && cost > 0 {
		if available-cost < account.ReserveCredits {
			return "预估消耗 " + formatG(cost) + " 后余额 " + formatG(available-cost) +
				" 低于保留积分 " + formatG(account.ReserveCredits)
		}
	}
	return ""
}

func formatG(value float64) string {
	return strconv.FormatFloat(value, 'g', -1, 64)
}

// CreditBlocks is the exported pure form used by tests and the picker.
func CreditBlocks(account AccountFace, free, sessionBound bool, cost, held float64) string {
	return creditBlocks(account, free, sessionBound, cost, held)
}

func itoaW64(value int64) string {
	if value == 0 {
		return "0"
	}
	if value < 0 {
		return "-" + itoaW64(-value)
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}

func itoaW(value int) string {
	return itoaW64(int64(value))
}

// EstimateCredits ports _estimate_credits: the highest credit-per-token
// ratio among this platform's recent paid rows for the same model,
// times a conservative output estimate (the caller's cap, or 4096).
// No sample falls back to minEstimateCredits; zero there means the
// precheck only enforces the balance floor and staleness.
func EstimateCredits(
	rows []LedgerRow,
	platform, model string,
	maxTokens int,
	minEstimateCredits float64,
) float64 {
	floor := minEstimateCredits
	name := BareModelName(model)
	bestRatio := 0.0
	for _, row := range rows {
		if row.Platform != "" && row.Platform != platform {
			continue
		}
		if BareModelName(row.Model) != name {
			continue
		}
		if row.TotalTokens > 0 && row.Credit > 0 {
			ratio := row.Credit / float64(row.TotalTokens)
			if ratio > bestRatio {
				bestRatio = ratio
			}
		}
	}
	outputTokens := 4096.0
	if maxTokens > 0 {
		outputTokens = float64(maxTokens)
	}
	estimate := 0.0
	if bestRatio > 0 {
		estimate = bestRatio * outputTokens
	}
	if floor > estimate {
		return floor
	}
	return estimate
}

// ReserveOverrideState persists the per-account floor override with
// three distinguishable states: inherit (absent), explicit zero (drain
// to zero), own number (positive).
type ReserveOverrideState struct {
	path string
}

// NewReserveOverrideState binds the override store to one state file.
func NewReserveOverrideState(path string) *ReserveOverrideState {
	return &ReserveOverrideState{path: path}
}

// Set stores the override: a positive number, an explicit 0 ("let this
// one drain"), or nil (inherit the platform floor). Negative is refused.
func (s *ReserveOverrideState) Set(uid string, value *float64) error {
	if value != nil && *value < 0 {
		return &ReserveError{"negative floor"}
	}
	current := s.load()
	if value == nil {
		delete(current, uid)
	} else {
		current[uid] = *value
	}
	return s.save(current)
}

// Get returns the stored override: nil = inherit, 0 = explicit no
// floor, positive = own floor.
func (s *ReserveOverrideState) Get(uid string) *float64 {
	current := s.load()
	raw, ok := current[uid]
	if !ok {
		return nil
	}
	value := raw
	return &value
}

// ReserveError is the refusal for a negative floor.
type ReserveError struct{ Message string }

func (e *ReserveError) Error() string { return e.Message }

func (s *ReserveOverrideState) load() map[string]float64 {
	out := map[string]float64{}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return out
	}
	var payload map[string]any
	if json.Unmarshal(raw, &payload) != nil {
		return out
	}
	for uid, value := range payload {
		if number, ok := value.(float64); ok {
			out[uid] = number
		}
	}
	return out
}

func (s *ReserveOverrideState) save(values map[string]float64) error {
	payload := map[string]any{}
	for uid, value := range values {
		payload[uid] = value
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.path, raw, 0o644)
}
