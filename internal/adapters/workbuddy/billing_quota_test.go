// Package workbuddy — P8 billing-meter tests. The shape comes from
// providers/workbuddy_native.py lines 3805-4054; the part ordering,
// expiry status and pack memory mirror the disciplines spelled out there.
package workbuddy_test

import (
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
)

func meterPayload(accounts ...map[string]any) map[string]any {
	rows := []any{}
	for _, account := range accounts {
		rows = append(rows, account)
	}
	return map[string]any{
		"data": map[string]any{"Response": map[string]any{
			"Data": map[string]any{"Accounts": rows},
		}},
	}
}

// The meter answer shapes into the console reading: the precise fields win
// over the coarse ones, and a missing third value is derived.
func TestTheMeterReadsEveryPackage(t *testing.T) {
	loc := time.Local
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, loc)
	payload := meterPayload(
		map[string]any{
			"PackageName":              "Pro",
			"CycleCapacitySize":        1000.0,
			"CycleCapacityUsed":        300.0,
			"CycleCapacityRemain":      700.0,
			"CycleCapacitySizePrecise": 1000.5,
			"CapacityUnit":             "credits",
			"CycleEndTime":             now.Add(10 * 24 * time.Hour).Format("2006-01-02 15:04:05"),
			"PackageCode":              "p_tcaca",
			"AccountAttributes": []any{
				map[string]any{"Key": "grantReason", "Value": "发放于 2026-12-03"},
			},
		},
	)
	quota := workbuddy.ParseBillingQuota(payload, float64(now.Unix()), loc)
	if !quota.Available {
		t.Fatalf("unavailable: %s", quota.Reason)
	}
	if len(quota.Parts) != 1 {
		t.Fatalf("parts = %d, want 1", len(quota.Parts))
	}
	part := quota.Parts[0]
	// The precise size wins over the coarse one.
	if part.Total != 1000.5 {
		t.Fatalf("total = %v, want 1000.5", part.Total)
	}
	if part.Used != 300 || part.Remaining != 700 {
		t.Fatalf("used/remaining = %v/%v", part.Used, part.Remaining)
	}
	if part.Unit != "credits" || part.Status != "active" {
		t.Fatalf("unit/status = %q/%q", part.Unit, part.Status)
	}
	if part.GrantReason != "发放于 2026-12-03" {
		t.Fatalf("grant reason = %q", part.GrantReason)
	}
	if part.ExpiresInDays == nil || *part.ExpiresInDays != 10 {
		t.Fatalf("expires_in_days = %v, want 10", part.ExpiresInDays)
	}
	if quota.Plan != "Pro" {
		t.Fatalf("plan = %q", quota.Plan)
	}
	if quota.Total != 1000.5 || quota.Used != 300 || quota.Remaining != 700 {
		t.Fatalf("totals = %v/%v/%v", quota.Total, quota.Used, quota.Remaining)
	}
	if quota.Utilization != 30.0 {
		t.Fatalf("utilization = %v, want 30", quota.Utilization)
	}
	if quota.DetailURL != "https://www.workbuddy.ai/profile/plan" {
		t.Fatalf("detail url = %q", quota.DetailURL)
	}
	row := quota.AsRow()
	if row["available"] != true || row["plan"] != "Pro" {
		t.Fatalf("row = %v", row)
	}
}

// A missing third value is derived from the other two instead of showing a
// zero.
func TestAMissingCapacitySideIsDerived(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.Local)
	// Used absent → size - remain.
	payload := meterPayload(map[string]any{
		"PackageName": "Pro", "CapacitySize": 100.0, "CapacityRemain": 40.0,
	})
	quota := workbuddy.ParseBillingQuota(payload, float64(now.Unix()), time.Local)
	if quota.Used != 60.0 {
		t.Fatalf("derived used = %v, want 60", quota.Used)
	}
	// Remain absent → size - used.
	payload = meterPayload(map[string]any{
		"PackageName": "Pro", "CapacitySize": 100.0, "CapacityUsed": 70.0,
	})
	quota = workbuddy.ParseBillingQuota(payload, float64(now.Unix()), time.Local)
	if quota.Remaining != 30.0 {
		t.Fatalf("derived remaining = %v, want 30", quota.Remaining)
	}
}

// Status: used_up, expired, expiring (≤3 days), active.
func TestPackageStatusAndOrdering(t *testing.T) {
	loc := time.Local
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, loc)
	payload := meterPayload(
		map[string]any{
			"PackageName": "used", "CapacitySize": 10.0, "CapacityRemain": 0.0,
			"CapacityUsed": 10.0, "CycleEndTime": now.Add(48 * time.Hour).Format("2006-01-02 15:04:05"),
		},
		map[string]any{
			"PackageName": "expiring", "CapacitySize": 10.0, "CapacityRemain": 5.0,
			"CycleEndTime": now.Add(2 * 24 * time.Hour).Format("2006-01-02 15:04:05"),
		},
		map[string]any{
			"PackageName": "later", "CapacitySize": 20.0, "CapacityRemain": 20.0,
			"CycleEndTime": now.Add(20 * 24 * time.Hour).Format("2006-01-02 15:04:05"),
		},
		map[string]any{
			"PackageName": "expired", "CapacitySize": 30.0, "CapacityRemain": 30.0,
			"CycleEndTime": now.Add(-24 * time.Hour).Format("2006-01-02 15:04:05"),
		},
	)
	quota := workbuddy.ParseBillingQuota(payload, float64(now.Unix()), loc)
	byName := map[string]workbuddy.PackagePart{}
	for _, part := range quota.Parts {
		byName[part.Name] = part
	}
	if byName["used"].Status != "used_up" {
		t.Fatalf("used status = %q", byName["used"].Status)
	}
	if byName["expiring"].Status != "expiring" {
		t.Fatalf("expiring status = %q", byName["expiring"].Status)
	}
	if byName["expired"].Status != "expired" {
		t.Fatalf("expired status = %q", byName["expired"].Status)
	}
	if byName["later"].Status != "active" {
		t.Fatalf("later status = %q", byName["later"].Status)
	}
	// Soonest expiry first, used-up last.
	order := []string{}
	for _, part := range quota.Parts {
		order = append(order, part.Name)
	}
	if order[0] != "expired" || order[len(order)-1] != "used" {
		t.Fatalf("order = %v, want expired first and used last", order)
	}
	// The earliest expiring pack is the soonest one with remaining > 0 and a date.
	// "expiring" is 2 days out; "expired" has a date but remaining>0 and
	// comes first — the legacy next() takes the first non-used_up dated pack.
	if quota.EarliestExpiring == nil || quota.EarliestExpiring.Name != "expired" {
		t.Fatalf("earliest = %+v", quota.EarliestExpiring)
	}
}

// The plan is the first package whose name does not say bonus or pack.
func TestThePlanSkipsBonusAndPackNames(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.Local)
	payload := meterPayload(
		map[string]any{"PackageName": "Welcome Bonus", "CapacitySize": 10.0, "CapacityRemain": 10.0},
		map[string]any{"PackageName": "Starter Pack", "CapacitySize": 10.0, "CapacityRemain": 10.0},
		map[string]any{"PackageName": "Pro Monthly", "CapacitySize": 10.0, "CapacityRemain": 10.0},
	)
	quota := workbuddy.ParseBillingQuota(payload, float64(now.Unix()), time.Local)
	if quota.Plan != "Pro Monthly" {
		t.Fatalf("plan = %q", quota.Plan)
	}
}

// An empty Accounts list is an empty reading, not a failure.
func TestAnEmptyMeterAnswerIsAnEmptyReading(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.Local)
	quota := workbuddy.ParseBillingQuota(meterPayload(), float64(now.Unix()), time.Local)
	if !quota.Available {
		t.Fatalf("unavailable: %s", quota.Reason)
	}
	if len(quota.Parts) != 0 || quota.Total != 0 || quota.Utilization != 0 {
		t.Fatalf("quota = %+v", quota)
	}
	// The plan of an empty list is empty, not a made-up name.
	if quota.Plan != "" {
		t.Fatalf("plan = %q", quota.Plan)
	}
}

// A wrong envelope shape is refused, never guessed at.
func TestAWrongMeterShapeIsRefused(t *testing.T) {
	now := float64(time.Now().Unix())
	for _, payload := range []map[string]any{
		{},
		{"data": "oops"},
		{"data": map[string]any{"Response": map[string]any{"Data": map[string]any{"Accounts": "nope"}}}},
		{"data": map[string]any{"Response": map[string]any{"Data": nil}}},
	} {
		quota := workbuddy.ParseBillingQuota(payload, now, time.Local)
		if quota.Available || quota.Reason != "invalid shape" {
			t.Fatalf("payload %v → %+v, want invalid shape", payload, quota)
		}
	}
	// Malformed raw JSON.
	bad := workbuddy.ParseBillingQuotaRaw([]byte("nope"), now, time.Local)
	if bad.Available || bad.Reason != "invalid json" {
		t.Fatalf("bad json → %+v", bad)
	}
}

// The package time parser accepts both the local string and an epoch
// (seconds or milliseconds), and refuses garbage without a fake date.
func TestParsePackageTimeAcceptsBothShapes(t *testing.T) {
	loc := time.Local
	if parsed := workbuddy.ParsePackageTime("2026-12-23 15:04:05", loc); parsed == nil ||
		parsed.Format("2006-01-02 15:04:05") != "2026-12-23 15:04:05" {
		t.Fatalf("string parse = %v", parsed)
	}
	if parsed := workbuddy.ParsePackageTime("2026-12-23", loc); parsed == nil ||
		parsed.Format("2006-01-02") != "2026-12-23" {
		t.Fatalf("date-only parse = %v", parsed)
	}
	stamp := time.Date(2026, 12, 23, 15, 4, 5, 0, loc)
	if parsed := workbuddy.ParsePackageTime(float64(stamp.Unix()), loc); parsed == nil || parsed.Unix() != stamp.Unix() {
		t.Fatalf("epoch parse = %v", parsed)
	}
	if parsed := workbuddy.ParsePackageTime(float64(stamp.Unix()*1000), loc); parsed == nil || parsed.Unix() != stamp.Unix() {
		t.Fatalf("millisecond epoch parse = %v", parsed)
	}
	if parsed := workbuddy.ParsePackageTime(nil, loc); parsed != nil {
		t.Fatalf("nil parse = %v, want nil", parsed)
	}
	if parsed := workbuddy.ParsePackageTime("not a date", loc); parsed != nil {
		t.Fatalf("garbage parse = %v, want nil", parsed)
	}
}

// The HTTP face: a good answer shapes, a 401 refreshes once and retries,
// and every failure is reported rather than raised.
func TestQuotaFromMeterParsesAndRetriesOn401(t *testing.T) {
	loc := time.Local
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, loc)
	account := &workbuddy.AccountFields{
		UID: "u1", Domain: "www.workbuddy.ai", AccessToken: "tok", Enabled: true,
	}
	payload := meterPayload(map[string]any{
		"PackageName": "Pro", "CapacitySize": 1000.0, "CapacityRemain": 700.0,
	})
	calls := 0
	var gotURL string
	var gotHeaders map[string]string
	var gotBody map[string]any
	good := func(url string, headers map[string]string, body map[string]any) (int, map[string]any, error) {
		calls++
		gotURL, gotHeaders, gotBody = url, headers, body
		return 200, payload, nil
	}
	quota := workbuddy.QuotaFromMeter(account, float64(now.Unix()), loc, good, nil)
	if !quota.Available || quota.Total != 1000 {
		t.Fatalf("quota = %+v", quota)
	}
	if gotURL != "https://www.workbuddy.ai/v2/billing/meter/get-user-resource" {
		t.Fatalf("url = %q", gotURL)
	}
	if gotHeaders["Authorization"] != "Bearer tok" || gotHeaders["X-User-Id"] != "u1" ||
		gotHeaders["X-Domain"] != "www.workbuddy.ai" || gotHeaders["X-Product"] != "SaaS" {
		t.Fatalf("headers = %v", gotHeaders)
	}
	if !strings.HasPrefix(gotHeaders["User-Agent"], "WorkBuddy/5.11.7 ") {
		t.Fatalf("ua = %q", gotHeaders["User-Agent"])
	}
	if gotBody["PageNumber"] != 1 || gotBody["PageSize"] != 100 || gotBody["ProductCode"] != "p_tcaca" {
		t.Fatalf("body = %v", gotBody)
	}
	if gotBody["PackageEndTimeRangeEnd"] != "2036-01-01 00:00:00" {
		t.Fatalf("range end = %v", gotBody["PackageEndTimeRangeEnd"])
	}
	// 401 → one refresh → retry with the rotated token.
	calls = 0
	refreshed := 0
	first401 := true
	refreshing := func() bool {
		refreshed++
		account.AccessToken = "fresh"
		return true
	}
	post := func(url string, headers map[string]string, body map[string]any) (int, map[string]any, error) {
		calls++
		if first401 {
			first401 = false
			return 401, nil, nil
		}
		if headers["Authorization"] != "Bearer fresh" {
			t.Errorf("retry did not use the fresh token: %q", headers["Authorization"])
		}
		return 200, payload, nil
	}
	quota = workbuddy.QuotaFromMeter(account, float64(now.Unix()), loc, post, refreshing)
	if !quota.Available || refreshed != 1 || calls != 2 {
		t.Fatalf("quota = %+v refreshed=%d calls=%d", quota, refreshed, calls)
	}
	// A refresh that fails says the login expired.
	quota = workbuddy.QuotaFromMeter(account, float64(now.Unix()), loc,
		func(string, map[string]string, map[string]any) (int, map[string]any, error) { return 401, nil, nil },
		func() bool { return false })
	if quota.Available || quota.Reason != "登录已过期" {
		t.Fatalf("quota = %+v", quota)
	}
	// A transport error carries its own text.
	quota = workbuddy.QuotaFromMeter(account, float64(now.Unix()), loc,
		func(string, map[string]string, map[string]any) (int, map[string]any, error) {
			return -1, nil, &workbuddy.EgressError{Code: "egress_unavailable", Message: "出口不可用：no slot"}
		}, nil)
	if quota.Available || !strings.Contains(quota.Reason, "出口不可用") {
		t.Fatalf("quota = %+v", quota)
	}
	// HTTP status >= 400 (other than 401) is reported.
	quota = workbuddy.QuotaFromMeter(account, float64(now.Unix()), loc,
		func(string, map[string]string, map[string]any) (int, map[string]any, error) { return 502, nil, nil }, nil)
	if quota.Available || quota.Reason != "HTTP 502" {
		t.Fatalf("quota = %+v", quota)
	}
	// A nil payload with 200 is bad JSON.
	quota = workbuddy.QuotaFromMeter(account, float64(now.Unix()), loc,
		func(string, map[string]string, map[string]any) (int, map[string]any, error) { return 200, nil, nil }, nil)
	if quota.Available || quota.Reason != "invalid json" {
		t.Fatalf("quota = %+v", quota)
	}
	// No transport at all.
	if quota = workbuddy.QuotaFromMeter(account, float64(now.Unix()), loc, nil, nil); quota.Available {
		t.Fatal("a nil transport produced a reading")
	}
}

// The 60 s cache serves inside the window and force= bypasses it.
func TestBillingQuotaCacheHonoursTTLAndForce(t *testing.T) {
	cache := workbuddy.NewBillingQuotaCache()
	quota := workbuddy.BillingQuota{Available: true, Total: 100}
	cache.Put("u1", 1_000, quota)
	if got, ok := cache.Get("u1", 1_030, false); !ok || got.Total != 100 {
		t.Fatalf("inside ttl = %+v ok=%v", got, ok)
	}
	if _, ok := cache.Get("u1", 1_030, true); ok {
		t.Fatal("force served the cache")
	}
	if _, ok := cache.Get("u1", 1_061, false); ok {
		t.Fatal("the entry outlived the ttl")
	}
	cache.Drop("u1")
	if _, ok := cache.Get("u1", 1_000, false); ok {
		t.Fatal("drop did not clear")
	}
}

// RememberPacks keeps only dated, live, non-empty packs and carries the
// epoch instant the picker reads.
func TestRememberPacksKeepsOnlyLiveDatedPacks(t *testing.T) {
	loc := time.Local
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, loc)
	d := func(offset time.Duration) *int { days := int(offset.Hours() / 24); return &days }
	quota := workbuddy.BillingQuota{Available: true, Parts: []workbuddy.PackagePart{
		{Name: "live", Remaining: 10, ExpiresAt: now.Add(5 * 24 * time.Hour).Format("2006-01-02 15:04:05"), ExpiresInDays: d(5 * 24 * time.Hour)},
		{Name: "expired", Remaining: 10, ExpiresAt: now.Add(-1 * 24 * time.Hour).Format("2006-01-02 15:04:05")},
		{Name: "empty", Remaining: 0, ExpiresAt: now.Add(5 * 24 * time.Hour).Format("2006-01-02 15:04:05")},
		{Name: "undated", Remaining: 10, ExpiresAt: ""},
	}}
	packs := workbuddy.RememberPacks(quota, float64(now.Unix()), loc)
	if len(packs) != 1 || packs[0].Remain != 10 || packs[0].Status != 0 {
		t.Fatalf("packs = %+v", packs)
	}
	want := float64(now.Add(5 * 24 * time.Hour).Unix())
	if packs[0].ExpireAt != want {
		t.Fatalf("expire_at = %v, want %v", packs[0].ExpireAt, want)
	}
}
