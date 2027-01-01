// Package quotastats ports legacy console/quota_stats.py: the remaining-quota
// estimate for the console's usage page.
//
// The upstream only sends a percentage plus the instant the window reopens, so
// the allowance is inferred: a hit (an account reaching 100% for a model) shows
// what that account spent inside its window, the budget is the mean of the
// observed hits (or a pinned KNOWN_BUDGETS value), and a model with no hit
// falls back to its largest trailing spend times ESTIMATE_HEADROOM, flagged as
// an estimate. Windows are anchored at the account's own reset instant, not at
// midnight. Only reported free models get a row; nothing ran yesterday or
// today means inactive (out of the totals, sample kept).
package quotastats

import (
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Beijing is the fixed UTC+8 zone every human-facing stamp uses.
var Beijing = time.FixedZone("CST", 8*3600)

// WindowSeconds is the upstream's quota window (24 h).
const WindowSeconds = 24 * 3600.0

// EstimateHeadroom is applied to a trailing spend when no hit is observed.
const EstimateHeadroom = 2.0

// HitTTLSeconds is how long a hit record stays meaningful (7 days).
const HitTTLSeconds = 7 * 24 * 3600.0

// ReportedModels is the whitelist of models the quota block reports on when the
// caller has no live free-model list.
var ReportedModels = []string{
	"deepseek-v4.1-flash",
	"glm-5.3-flash",
	"hy4.1-flash",
	"hy4flash-free",
}

// KnownBudgets are pinned per-account budgets in tokens per window; zero means
// "no pinned value", so the measured/estimated paths decide.
var KnownBudgets = map[string]float64{
	"deepseek-v4.1-flash":    50_000_000.0,
	"deepseek-v4.1-flash-sg": 0.0,
	"glm-5.3-flash":          50_000_000.0,
	"hy4.1-flash":            0.0,
	"hy4flash-free":          0.0,
	"kimi-k3.2-flash":        0.0,
}

// WindowSecondsByModel overrides the window length for models measured to
// reset on a shorter cadence.
var WindowSecondsByModel = map[string]float64{
	"kimi-k3.2-flash": 5 * 3600.0,
}

// Account is the slice of a live workbuddy account build_quota reads, named
// after the legacy attributes it mirrors.
type Account struct {
	UID            string
	Label          string
	Nickname       string
	DisabledReason string
	CooldownUntil  float64
	RefreshRevoked bool
	ModelQuota     map[string]map[string]any
}

// AccountSpend is one account's token spend for one model in its window.
type AccountSpend struct {
	Account string
	Label   string
	Tokens  float64
	LastAt  float64
	Percent *float64
	ResetAt float64
	Usable  bool
	Reason  string
}

// ModelQuota is one model's inferred budget and per-account remainders.
type ModelQuota struct {
	Model        string
	Label        string
	Budget       float64
	BudgetSource string
	HitAccounts  int
	Estimated    bool
	Active       bool
	Accounts     []AccountSpend
}

// Remaining sums the usable accounts' remainders; spent, cooling or disabled
// accounts contribute zero, and an account with neither a percent nor any
// spend is not a sample at all.
func (m *ModelQuota) Remaining() float64 {
	total := 0.0
	for _, item := range m.Accounts {
		if !item.Usable {
			continue
		}
		if item.Percent != nil {
			left := m.Budget * (100.0 - *item.Percent) / 100.0
			if left < 0 {
				left = 0
			}
			total += left
		} else if item.Tokens > 0 {
			left := m.Budget - item.Tokens
			if left < 0 {
				left = 0
			}
			total += left
		}
	}
	return total
}

// Capacity is the budget times the number of usable accounts that reported
// something (a percent or spend): the denominator has the same shape as the
// numerator.
func (m *ModelQuota) Capacity() float64 {
	counted := 0
	for _, item := range m.Accounts {
		if !item.Usable {
			continue
		}
		if item.Percent != nil || item.Tokens > 0 {
			counted++
		}
	}
	return m.Budget * float64(counted)
}

// RemainingPercent is the remainder over the pool's total capacity, clamped to
// 0..100; with an unknown budget (0) it falls back to the mean of the
// upstream-reported remaining percentages, and nil when nothing was reported.
func (m *ModelQuota) RemainingPercent() *float64 {
	total := m.Capacity()
	if total > 0 {
		value := m.Remaining() / total * 100.0
		if value < 0 {
			value = 0
		}
		if value > 100 {
			value = 100
		}
		return &value
	}
	var reported []float64
	for _, item := range m.Accounts {
		if item.Usable && item.Percent != nil {
			value := 100.0 - *item.Percent
			if value < 0 {
				value = 0
			}
			if value > 100 {
				value = 100
			}
			reported = append(reported, value)
		}
	}
	if len(reported) == 0 {
		return nil
	}
	sum := 0.0
	for _, value := range reported {
		sum += value
	}
	mean := sum / float64(len(reported))
	return &mean
}

// BareModel normalises a model name for grouping: drop the provider/ prefix
// and lower-case.
func BareModel(model string) string {
	text := strings.TrimSpace(model)
	if slash := strings.LastIndex(text, "/"); slash >= 0 {
		text = text[slash+1:]
	}
	return strings.ToLower(text)
}

// DisplayModel is the readable spelling for grouping: the same prefix strip,
// keeping the spelling seen.
func DisplayModel(model string) string {
	text := strings.TrimSpace(model)
	if slash := strings.LastIndex(text, "/"); slash >= 0 {
		text = text[slash+1:]
	}
	return text
}

// WindowSecondsFor is the window length for a model (default 24 h).
func WindowSecondsFor(model string) float64 {
	bare := strings.ToLower(BareModel(model))
	if span, found := WindowSecondsByModel[bare]; found {
		return span
	}
	if strings.HasPrefix(bare, "kimi-k3.2") {
		return 5 * 3600.0
	}
	return WindowSeconds
}

// number mirrors legacy _number: float(value or 0), failures become 0.
func number(value any) float64 {
	switch typed := value.(type) {
	case nil:
		return 0
	case float64:
		return typed
	case float32:
		return float64(typed)
	case int:
		return float64(typed)
	case int64:
		return float64(typed)
	case bool:
		if typed {
			return 1
		}
		return 0
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return 0
		}
		parsed, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return 0
		}
		return parsed
	}
	return 0
}

func truthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0
	case int:
		return typed != 0
	}
	return true
}

// pyStrOr mirrors Python str(value or fallback) for the JSON scalars the
// ledger carries.
func pyStrOr(value any, fallback string) string {
	if !truthy(value) {
		return fallback
	}
	switch typed := value.(type) {
	case string:
		return typed
	case bool:
		return "True"
	case float64:
		if typed == float64(int64(typed)) {
			return strconv.FormatInt(int64(typed), 10)
		}
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case int:
		return strconv.Itoa(typed)
	}
	return fallback
}

// pyRound rounds like Python round(value, digits): exact binary value, ties to
// even.
func pyRound(value float64, digits int) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return value
	}
	text := strconv.FormatFloat(value, 'f', digits, 64)
	parsed, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return value
	}
	if parsed == 0 {
		return 0
	}
	return parsed
}

func firstRunes(text string, count int) string {
	runes := []rune(text)
	if len(runes) <= count {
		return text
	}
	return string(runes[:count])
}

// windowStart is the start of the account's current window, anchored at
// reset_at - span; a reset instant already in the past means the window rolled
// over and began at that instant (clamped to one period back); only a missing
// reset_at falls back to a trailing window.
func windowStart(resetAt, now, span float64) float64 {
	if span <= 0 {
		span = WindowSeconds
	}
	if resetAt <= 0 {
		return now - span
	}
	if resetAt <= now {
		floor := now - span
		if resetAt > floor {
			return resetAt
		}
		return floor
	}
	return resetAt - span
}

type rowKey struct {
	account string
	model   string
}

// rowsByAccountModel groups ledger rows by (account, bare model), newest
// last, and returns canonical -> first spelling seen.
func rowsByAccountModel(rows []map[string]any, since float64) (map[rowKey][]map[string]any, []rowKey, map[string]string) {
	grouped := map[rowKey][]map[string]any{}
	order := []rowKey{}
	spelling := map[string]string{}
	for _, row := range rows {
		at := number(row["at"])
		if at < since {
			continue
		}
		account := pyStrOr(row["account_id"], pyStrOr(row["account_label"], ""))
		raw := pyStrOr(row["model"], "")
		model := BareModel(raw)
		if account == "" || model == "" {
			continue
		}
		if _, found := spelling[model]; !found {
			spelling[model] = DisplayModel(raw)
		}
		key := rowKey{account: account, model: model}
		if _, found := grouped[key]; !found {
			order = append(order, key)
		}
		grouped[key] = append(grouped[key], row)
	}
	for _, bucket := range grouped {
		sort.SliceStable(bucket, func(i, j int) bool {
			return number(bucket[i]["at"]) < number(bucket[j]["at"])
		})
	}
	return grouped, order, spelling
}

// spendInWindow sums total_tokens (or prompt+completion) of rows inside
// [start, now] and returns (tokens, lastAt).
func spendInWindow(bucket []map[string]any, start, now float64) (float64, float64) {
	tokens := 0.0
	lastAt := 0.0
	for _, row := range bucket {
		at := number(row["at"])
		if at < start || at > now {
			continue
		}
		total := number(row["total_tokens"])
		if total == 0 {
			total = number(row["prompt_tokens"]) + number(row["completion_tokens"])
		}
		tokens += total
		if at > lastAt {
			lastAt = at
		}
	}
	return tokens, lastAt
}

type liveQuota struct {
	percent float64
	resetAt float64
}

// BuildQuota is the legacy build_quota. accounts may be nil (the pool could
// not be read: the block renders from the ledger alone). freeModels nil means
// the REPORTED_MODELS whitelist; a non-nil slice replaces it. now is epoch
// seconds; zero means time.Now().
func BuildQuota(rows []map[string]any, accounts []Account, platform string, now float64, freeModels []string) map[string]any {
	if now == 0 {
		now = float64(time.Now().UnixNano()) / 1e9
	}
	reported := map[string]bool{}
	if freeModels == nil {
		for _, model := range ReportedModels {
			reported[model] = true
		}
	} else {
		for _, model := range freeModels {
			reported[BareModel(model)] = true
		}
	}
	filtered := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if platform != "" && truthy(row["platform"]) && pyStrOr(row["platform"], "") != platform {
			continue
		}
		filtered = append(filtered, row)
	}

	live := map[rowKey]liveQuota{}
	labels := map[string]string{}
	parked := map[string]string{}
	poolAccounts := map[string]string{}
	aliasToCanonical := map[string]string{}
	for _, account := range accounts {
		uid := account.UID
		if uid == "" {
			continue
		}
		handle := account.Label
		if handle == "" {
			handle = account.Nickname
		}
		if handle == "" {
			handle = uid
		}
		labels[uid] = handle
		disabled := account.DisabledReason
		cooldown := account.CooldownUntil
		reason := ""
		if account.RefreshRevoked {
			reason = "已吊销：需重新登录"
		} else if disabled != "" {
			reason = "已停用：" + firstRunes(disabled, 40)
		} else if cooldown > now {
			reason = "冷却中"
		}
		poolAccounts[uid] = reason
		for _, alias := range []string{uid, handle, account.Nickname} {
			if alias != "" {
				aliasToCanonical[alias] = uid
			}
		}
		if reason != "" {
			parked[uid] = reason
		}
		for model, entry := range account.ModelQuota {
			if entry == nil {
				continue
			}
			resetAt := number(entry["reset_at"])
			percent := number(entry["percent"])
			if resetAt != 0 && resetAt <= now {
				percent = 0
			}
			live[rowKey{account: uid, model: BareModel(model)}] = liveQuota{percent: percent, resetAt: resetAt}
		}
	}

	// A week of history, normalised onto the pool's canonical uid; when the
	// pool was read, ledger rows for accounts no longer in the pool are
	// dropped so a deleted account disappears at once.
	rawGrouped, rawOrder, spelling := rowsByAccountModel(filtered, now-HitTTLSeconds)
	grouped := map[rowKey][]map[string]any{}
	poolKnown := len(poolAccounts) > 0
	for _, key := range rawOrder {
		bucket := rawGrouped[key]
		canonical := aliasToCanonical[key.account]
		if poolKnown {
			if canonical == "" {
				continue
			}
		} else {
			canonical = key.account
		}
		target := rowKey{account: canonical, model: key.model}
		grouped[target] = append(grouped[target], bucket...)
	}
	for _, bucket := range grouped {
		sort.SliceStable(bucket, func(i, j int) bool {
			return number(bucket[i]["at"]) < number(bucket[j]["at"])
		})
	}

	modelNames := map[string]bool{}
	for key := range grouped {
		modelNames[key.model] = true
	}
	for key := range live {
		modelNames[key.model] = true
	}
	if poolKnown {
		for model := range reported {
			modelNames[model] = true
		}
	}
	names := make([]string, 0, len(modelNames))
	for name := range modelNames {
		names = append(names, name)
	}
	sort.Strings(names)
	models := map[string]*ModelQuota{}
	for _, name := range names {
		if !reported[name] {
			continue
		}
		label, found := spelling[name]
		if !found {
			label = name
		}
		models[name] = &ModelQuota{Model: name, Label: label, Active: true}
	}

	for _, model := range names {
		entry := models[model]
		if entry == nil {
			continue
		}
		accountSet := map[string]bool{}
		for key := range grouped {
			if key.model == model {
				accountSet[key.account] = true
			}
		}
		if poolKnown {
			for acct := range poolAccounts {
				accountSet[acct] = true
			}
		}
		accts := make([]string, 0, len(accountSet))
		for acct := range accountSet {
			accts = append(accts, acct)
		}
		sort.Strings(accts)
		for _, acct := range accts {
			quota, ok := live[rowKey{account: acct, model: model}]
			start := windowStart(quota.resetAt, now, WindowSecondsFor(model))
			tokens, lastAt := spendInWindow(grouped[rowKey{account: acct, model: model}], start, now)
			shown := labels[acct]
			if shown == "" {
				shown = acct
			}
			spend := AccountSpend{
				Account: acct,
				Label:   shown,
				Tokens:  tokens,
				LastAt:  lastAt,
				ResetAt: quota.resetAt,
				Usable:  true,
			}
			if ok {
				percent := quota.percent
				spend.Percent = &percent
			}
			if reason, isParked := parked[acct]; isParked {
				spend.Usable = false
				spend.Reason = reason
			}
			entry.Accounts = append(entry.Accounts, spend)
		}
	}

	for _, entry := range models {
		activeFrom := now - WindowSeconds
		entry.Active = false
		for _, item := range entry.Accounts {
			if item.LastAt >= activeFrom || (item.Percent != nil && *item.Percent > 0) {
				entry.Active = true
				break
			}
		}
		if pinned := KnownBudgets[entry.Model]; pinned != 0 {
			entry.Budget = pinned
			entry.BudgetSource = "known"
			entry.HitAccounts = 0
			for _, item := range entry.Accounts {
				percent := 0.0
				if item.Percent != nil {
					percent = *item.Percent
				}
				if percent >= 100 {
					entry.HitAccounts++
				}
			}
			entry.Estimated = false
			continue
		}
		var hitSamples []float64
		for _, item := range entry.Accounts {
			if item.Percent != nil && *item.Percent >= 100 && item.Tokens > 0 {
				hitSamples = append(hitSamples, item.Tokens)
			}
		}
		if len(hitSamples) > 0 {
			sum := 0.0
			for _, value := range hitSamples {
				sum += value
			}
			entry.Budget = sum / float64(len(hitSamples))
			entry.BudgetSource = "hit"
			entry.HitAccounts = len(hitSamples)
			entry.Estimated = false
			continue
		}
		maximum := 0.0
		for _, item := range entry.Accounts {
			if item.Tokens > maximum {
				maximum = item.Tokens
			}
		}
		if maximum > 0 {
			entry.Budget = maximum * EstimateHeadroom
		} else {
			entry.Budget = 0
		}
		entry.BudgetSource = "estimated"
		entry.HitAccounts = 0
		entry.Estimated = true
	}

	ordered := make([]*ModelQuota, 0, len(models))
	for _, entry := range models {
		ordered = append(ordered, entry)
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].Active != ordered[j].Active {
			return ordered[i].Active
		}
		return ordered[i].Model < ordered[j].Model
	})
	total := 0.0
	for _, item := range ordered {
		if item.Active {
			total += item.Remaining()
		}
	}

	modelRows := make([]map[string]any, 0, len(ordered))
	for _, item := range ordered {
		remainingPercent := any(nil)
		if value := item.RemainingPercent(); value != nil {
			remainingPercent = pyRound(*value, 1)
		}
		spends := append([]AccountSpend{}, item.Accounts...)
		sort.SliceStable(spends, func(i, j int) bool { return spends[i].Tokens > spends[j].Tokens })
		accountRows := make([]map[string]any, 0, len(spends))
		for _, spend := range spends {
			percent := any(nil)
			if spend.Percent != nil {
				percent = *spend.Percent
			}
			resetText := ""
			if spend.ResetAt != 0 {
				sec, frac := math.Modf(spend.ResetAt)
				resetText = time.Unix(int64(sec), int64(frac*1e9)).In(Beijing).Format("01-02 15:04")
			}
			accountRows = append(accountRows, map[string]any{
				"account":  spend.Account,
				"label":    spend.Label,
				"tokens":   pyRound(spend.Tokens, 1),
				"percent":  percent,
				"reset_at": resetText,
				"usable":   spend.Usable,
				"reason":   spend.Reason,
			})
		}
		modelRows = append(modelRows, map[string]any{
			"model":             item.Model,
			"budget":            pyRound(item.Budget, 1),
			"budget_source":     item.BudgetSource,
			"hit_accounts":      item.HitAccounts,
			"estimated":         item.Estimated,
			"active":            item.Active,
			"window_hours":      int(WindowSecondsFor(item.Model) / 3600),
			"remaining":         pyRound(item.Remaining(), 1),
			"remaining_percent": remainingPercent,
			"accounts":          accountRows,
		})
	}
	generatedAt := time.Unix(int64(now), 0).In(Beijing).Format("2006-01-02 15:04:05")
	return map[string]any{
		"window_hours":    int(WindowSeconds / 3600),
		"models":          modelRows,
		"total_remaining": pyRound(total, 1),
		"generated_at":    generatedAt,
	}
}
