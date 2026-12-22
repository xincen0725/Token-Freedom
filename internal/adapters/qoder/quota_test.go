// Package qoder — P8 quota-pool tests. The parse cases are the legacy
// test_qoder_native.py cases (lines 1255-1387 and 1526-1573) ported
// verbatim; the cache and HTTP cases cover lines 1942-2009.
package qoder_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/qoder"
)

// The response carries four credit pools. The adapter used to read two of
// them, so a team account whose credits live in the organisation pool
// showed "0 left" while it still had hundreds.
func TestParseQuotaReadsEveryPool(t *testing.T) {
	data := map[string]any{
		"userType":   "personal_standard",
		"usageType":  "credits",
		"userQuota":  map[string]any{"total": 1000, "used": 300, "remaining": 700},
		"addOnQuota": map[string]any{"total": 200, "used": 50, "remaining": 150},
		// The organisation pool spells its size cap, not total.
		"orgResourcePackage": map[string]any{
			"cap": 500, "used": 100, "remaining": 400,
			"percentage": 20, "available": true, "unit": "credits",
		},
		"dedicatedResourcePackages": []any{
			map[string]any{"id": "d1", "name": "Team A", "total": 300, "used": 30,
				"remaining": 270, "available": true},
		},
	}
	quota := qoder.ParseQuota(data)
	if quota.Total != 2000.0 {
		t.Fatalf("total = %v, want 2000", quota.Total)
	}
	if quota.Used != 480.0 {
		t.Fatalf("used = %v, want 480", quota.Used)
	}
	if quota.Remaining != 1520.0 {
		t.Fatalf("remaining = %v, want 1520", quota.Remaining)
	}
	names := []string{}
	for _, part := range quota.Parts {
		names = append(names, part.Name)
	}
	want := []string{"套餐", "加购/签到", "组织资源包", "Team A"}
	if len(names) != len(want) {
		t.Fatalf("names = %v, want %v", names, want)
	}
	for index := range want {
		if names[index] != want[index] {
			t.Fatalf("names = %v, want %v", names, want)
		}
	}
}

// A member of two teams sees two pools; summing them hides which is dry.
func TestParseQuotaKeepsTeamPoolsAsSeparateRows(t *testing.T) {
	data := map[string]any{
		"dedicatedResourcePackages": []any{
			map[string]any{"id": "d1", "name": "Team A", "total": 100, "used": 100, "remaining": 0},
			map[string]any{"id": "d2", "name": "Team B", "total": 100, "used": 0, "remaining": 100},
		},
	}
	names := []string{}
	for _, part := range qoder.ParseQuota(data).Parts {
		names = append(names, part.Name)
	}
	if len(names) != 2 || names[0] != "Team A" || names[1] != "Team B" {
		t.Fatalf("names = %v", names)
	}
}

// A package with no name gets the numbered fallback.
func TestParseQuotaFallsBackWhenAPackageHasNoName(t *testing.T) {
	data := map[string]any{
		"dedicatedResourcePackages": []any{
			map[string]any{"total": 10, "used": 0, "remaining": 10},
		},
	}
	parts := qoder.ParseQuota(data).Parts
	if len(parts) != 1 || parts[0].Name != "专属资源包 1" {
		t.Fatalf("parts = %+v", parts)
	}
}

// Millisecond expiry is converted to seconds.
func TestParseQuotaConvertsMillisecondExpiry(t *testing.T) {
	data := map[string]any{
		"dedicatedResourcePackages": []any{
			map[string]any{"name": "T", "total": 10, "used": 0, "remaining": 10,
				"expiresAt": 1767225600000},
		},
	}
	parts := qoder.ParseQuota(data).Parts
	if len(parts) != 1 || parts[0].ExpiresAt == nil || *parts[0].ExpiresAt != 1767225600 {
		t.Fatalf("parts = %+v", parts)
	}
}

// An unavailable package is marked inactive.
func TestParseQuotaMarksAnUnavailablePackage(t *testing.T) {
	data := map[string]any{
		"dedicatedResourcePackages": []any{
			map[string]any{"name": "T", "total": 10, "used": 0, "remaining": 10, "available": false},
		},
	}
	parts := qoder.ParseQuota(data).Parts
	if len(parts) != 1 || !parts[0].Inactive {
		t.Fatalf("parts = %+v", parts)
	}
}

// The upstream counts pools this parser may not know about yet.
func TestParseQuotaPrefersTheUpstreamPercentage(t *testing.T) {
	data := map[string]any{
		"totalUsagePercentage": 91.5,
		"userQuota":            map[string]any{"total": 100, "used": 10, "remaining": 90},
	}
	if got := qoder.ParseQuota(data).Percentage; got != 91.5 {
		t.Fatalf("percentage = %v, want 91.5", got)
	}
}

// With no upstream percentage the parser derives it from used/total.
func TestParseQuotaDerivesThePercentageWhenAbsent(t *testing.T) {
	data := map[string]any{"userQuota": map[string]any{"total": 200, "used": 50, "remaining": 150}}
	if got := qoder.ParseQuota(data).Percentage; got != 25.0 {
		t.Fatalf("percentage = %v, want 25", got)
	}
}

// isQuotaExceeded defaults to "percentage >= 100" upstream; reading a
// missing field as false reported a drained account as fine.
func TestParseQuotaDerivesExceededFromThePercentage(t *testing.T) {
	drained := map[string]any{
		"totalUsagePercentage": 100,
		"userQuota":            map[string]any{"total": 10, "used": 10, "remaining": 0},
	}
	if !qoder.ParseQuota(drained).Exceeded {
		t.Fatal("a drained account was not marked exceeded")
	}
	fresh := map[string]any{"userQuota": map[string]any{"total": 10, "used": 1, "remaining": 9}}
	if qoder.ParseQuota(fresh).Exceeded {
		t.Fatal("a fresh account was marked exceeded")
	}
	// An explicit isQuotaExceeded always wins.
	explicit := map[string]any{
		"isQuotaExceeded": true,
		"userQuota":       map[string]any{"total": 10, "used": 0, "remaining": 10},
	}
	if !qoder.ParseQuota(explicit).Exceeded {
		t.Fatal("an explicit isQuotaExceeded was ignored")
	}
}

// The tier and upgrade fields ride through.
func TestParseQuotaCarriesTheTierAndUpgradeFields(t *testing.T) {
	data := map[string]any{
		"isHighestTier":       true,
		"upgradeUrl":          "https://qoder.com/upgrade",
		"isPlanQuotaProrated": true,
		"userQuota":           map[string]any{"total": 10, "used": 0, "remaining": 10},
	}
	quota := qoder.ParseQuota(data)
	if !quota.IsHighestTier {
		t.Fatal("is_highest_tier = false")
	}
	if !quota.PlanProrated {
		t.Fatal("plan_prorated = false")
	}
	if quota.UpgradeURL != "https://qoder.com/upgrade" {
		t.Fatalf("upgrade_url = %q", quota.UpgradeURL)
	}
}

// The console's bar reads utilization; Qoder never set it, so the bar sat
// at 0 % on every account regardless of spend.
func TestParseQuotaPublishesTheUtilizationTheConsoleReads(t *testing.T) {
	data := map[string]any{
		"totalUsagePercentage": 91.5,
		"userQuota":            map[string]any{"total": 100, "used": 10, "remaining": 90},
	}
	if got := qoder.ParseQuota(data).Utilization; got != 91.5 {
		t.Fatalf("utilization = %v, want 91.5", got)
	}
}

// totalUsagePercentage arrives as a 0-1 ratio, not a percentage. Measured
// 2026-12-04: an account that had spent 13 of 1000 credits answered 0.01.
// Reading that as "0.01 %" put every account's bar at 0.
func TestARatioPercentageIsRescaledTo0To100(t *testing.T) {
	data := map[string]any{
		"totalUsagePercentage": 0.01,
		"userQuota":            map[string]any{"total": 300.0, "used": 13.0, "remaining": 287.0},
		"addOnQuota":           map[string]any{"total": 700.0, "used": 0.0, "remaining": 700.0},
	}
	quota := qoder.ParseQuota(data)
	if quota.Percentage != 1.0 {
		t.Fatalf("percentage = %v, want 1.0", quota.Percentage)
	}
	if quota.Utilization != 1.0 {
		t.Fatalf("utilization = %v, want 1.0", quota.Utilization)
	}
}

// The rescale must not fire on a value that is already a percentage.
func TestAPercentageAlreadyAbove1IsLeftAlone(t *testing.T) {
	quota := qoder.ParseQuota(map[string]any{
		"totalUsagePercentage": 91.5,
		"userQuota":            map[string]any{"total": 100, "used": 91.5, "remaining": 8.5},
	})
	if quota.Percentage != 91.5 {
		t.Fatalf("percentage = %v, want 91.5", quota.Percentage)
	}
}

// 1 is ambiguous (all of it, or 1 %); the client resolves it as a ratio.
func TestTheBoundaryValue1IsReadAsARatio(t *testing.T) {
	if got := qoder.ParseQuota(map[string]any{"totalUsagePercentage": 1}).Percentage; got != 100.0 {
		t.Fatalf("percentage = %v, want 100.0", got)
	}
}

// A drained account is marked exceeded from the ratio.
func TestADrainedAccountIsMarkedExceededFromTheRatio(t *testing.T) {
	quota := qoder.ParseQuota(map[string]any{
		"totalUsagePercentage": 1.0,
		"userQuota":            map[string]any{"total": 100, "used": 100, "remaining": 0},
	})
	if !quota.Exceeded {
		t.Fatal("a drained account was not flagged")
	}
}

// A non-numeric percentage falls back to the derived one rather than
// becoming 0.
func TestANonNumericPercentageFallsBackToTheDerivedOne(t *testing.T) {
	if got := qoder.NormalizePercentage("0.5"); got != nil {
		t.Fatalf("a string percentage produced %v", *got)
	}
	quota := qoder.ParseQuota(map[string]any{
		"totalUsagePercentage": "nonsense",
		"userQuota":            map[string]any{"total": 100, "used": 25, "remaining": 75},
	})
	if quota.Percentage != 25.0 {
		t.Fatalf("percentage = %v, want the derived 25", quota.Percentage)
	}
}

// A pool with no size is dropped, not presented as zero.
func TestAPoolWithoutASizeIsDropped(t *testing.T) {
	quota := qoder.ParseQuota(map[string]any{
		"userQuota":          map[string]any{"used": 5},
		"orgResourcePackage": map[string]any{"cap": 50, "used": 1, "remaining": 49},
	})
	if len(quota.Parts) != 1 || quota.Parts[0].Name != "组织资源包" {
		t.Fatalf("parts = %+v", quota.Parts)
	}
	if quota.Total != 50 {
		t.Fatalf("total = %v, want 50", quota.Total)
	}
}

// The default unit is credits; usageType overrides it; the row carries the
// same keys the legacy dict did.
func TestTheSnapshotRowKeepsTheLegacyKeys(t *testing.T) {
	quota := qoder.ParseQuota(map[string]any{
		"userType":  "personal_standard",
		"usageType": "tokens",
		"userQuota": map[string]any{"total": 100, "used": 10, "remaining": 90},
	})
	row := quota.AsRow()
	if row["available"] != true || row["unit"] != "tokens" || row["user_type"] != "personal_standard" {
		t.Fatalf("row = %v", row)
	}
	if row["detail_url"] != "https://qoder.com/account/usage" {
		t.Fatalf("detail_url = %v", row["detail_url"])
	}
	parts, ok := row["parts"].([]any)
	if !ok || len(parts) != 1 {
		t.Fatalf("parts = %v", row["parts"])
	}
	part, _ := parts[0].(map[string]any)
	if part["name"] != "套餐" || part["total"] != 100.0 || part["unit"] != "credits" {
		t.Fatalf("part = %v", part)
	}
	// A refused reading has only available + reason.
	refused := qoder.QuotaSnapshot{Available: false, Reason: "HTTP 500"}.AsRow()
	if refused["available"] != false || refused["reason"] != "HTTP 500" {
		t.Fatalf("refused = %v", refused)
	}
	if _, ok := refused["total"]; ok {
		t.Fatal("a refused reading carried a total")
	}
}

// The measured header set: the account bearer plus the desktop identity.
func TestQuotaHeadersCarryTheDesktopIdentity(t *testing.T) {
	headers := qoder.QuotaHeaders("tok-9")
	if headers["Authorization"] != "Bearer tok-9" {
		t.Fatalf("authorization = %q", headers["Authorization"])
	}
	if headers["cosy-version"] != "0.4.8" {
		t.Fatalf("cosy-version = %q", headers["cosy-version"])
	}
	if headers["cosy-clienttype"] != "10" {
		t.Fatalf("cosy-clienttype = %q", headers["cosy-clienttype"])
	}
	if headers["User-Agent"] != "Qoder/1.1.75" {
		t.Fatalf("user-agent = %q", headers["User-Agent"])
	}
	if headers["Accept"] != "application/json" {
		t.Fatalf("accept = %q", headers["Accept"])
	}
}

// The HTTP face: a good body parses, a dead exit / bad status / bad JSON
// are reported rather than raised.
func TestQuotaFromUsageParsesAndReportsFailures(t *testing.T) {
	good := func(url string, headers map[string]string) ([]byte, error) {
		if url != qoder.QuotaUsageURL {
			t.Fatalf("url = %q", url)
		}
		if headers["Authorization"] != "Bearer tok-9" {
			t.Fatalf("authorization = %q", headers["Authorization"])
		}
		return []byte(`{"userQuota":{"total":1000,"used":300,"remaining":700},
			"addOnQuota":{"total":200,"used":50,"remaining":150}}`), nil
	}
	got := qoder.QuotaFromUsage("tok-9", good)
	if !got.Available || got.Total != 1200 || got.Used != 350 || got.Remaining != 850 {
		t.Fatalf("reading = %+v", got)
	}
	// A transport error is the reason verbatim.
	failing := func(string, map[string]string) ([]byte, error) {
		return nil, errors.New("出口不可用：slot-1 禁用")
	}
	if got := qoder.QuotaFromUsage("tok-9", failing); got.Available || !strings.Contains(got.Reason, "出口不可用") {
		t.Fatalf("failing = %+v", got)
	}
	// A nil transport is its own reason.
	if got := qoder.QuotaFromUsage("tok-9", nil); got.Available || !strings.Contains(got.Reason, "出口") {
		t.Fatalf("nil transport = %+v", got)
	}
	// Malformed JSON.
	badJSON := func(string, map[string]string) ([]byte, error) { return []byte("nope"), nil }
	if got := qoder.QuotaFromUsage("tok-9", badJSON); got.Available || got.Reason != "invalid json" {
		t.Fatalf("bad json = %+v", got)
	}
	// A non-object body is an invalid shape.
	badShape := func(string, map[string]string) ([]byte, error) { return []byte(`[1,2]`), nil }
	if got := qoder.QuotaFromUsage("tok-9", badShape); got.Available || got.Reason != "invalid shape" {
		t.Fatalf("bad shape = %+v", got)
	}
}

// The 60 s read cache serves inside the window and force= bypasses it.
func TestTheQuotaCacheHonoursTTLAndForce(t *testing.T) {
	cache := qoder.NewQuotaCache()
	snapshot := qoder.QuotaSnapshot{Available: true, Total: 100, Used: 10, Remaining: 90}
	cache.Put("u-1", 1_000, snapshot)
	if got, ok := cache.Get("u-1", 1_030, false); !ok || got.Total != 100 {
		t.Fatalf("inside the ttl: got=%+v ok=%v", got, ok)
	}
	if _, ok := cache.Get("u-1", 1_030, true); ok {
		t.Fatal("force=true still served the cache")
	}
	if _, ok := cache.Get("u-1", 1_061, false); ok {
		t.Fatal("the entry outlived the ttl")
	}
	if _, ok := cache.Get("u-2", 1_000, false); ok {
		t.Fatal("a foreign uid hit the cache")
	}
	cache.Drop("u-1")
	if _, ok := cache.Get("u-1", 1_000, false); ok {
		t.Fatal("drop did not clear the entry")
	}
}

// The tier the upstream stated rides on the snapshot so the caller can
// write it back to the account file.
func TestStatedUserTypeIsCarried(t *testing.T) {
	snapshot := qoder.ParseQuota(map[string]any{
		"userType":  "personal_professional",
		"userQuota": map[string]any{"total": 10, "used": 1, "remaining": 9},
	})
	if got := qoder.StatedUserType(snapshot); got != "personal_professional" {
		t.Fatalf("stated tier = %q", got)
	}
	empty := qoder.ParseQuota(map[string]any{
		"userQuota": map[string]any{"total": 10, "used": 1, "remaining": 9},
	})
	if got := qoder.StatedUserType(empty); got != "" {
		t.Fatalf("stated tier = %q, want empty", got)
	}
}
