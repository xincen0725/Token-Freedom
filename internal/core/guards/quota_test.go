package guards_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/guards"
)

func f64(v float64) *float64 { return &v }

func readGuardDoc(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("guards.json is not JSON: %v\n%s", err, raw)
	}
	return doc
}

// A zero recorded with a platform TTL is persisted and keeps blocking past
// any probe horizon inside the TTL; a zero with neither TTL nor refill
// stamp stays in memory only (persisting it would park the account forever).
func TestQuotaStatePersistsAZeroOnlyWhenItHasAnEnd(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "guards.json")
	now := 1_800_000_000.0
	state := guards.NewQuotaState(path, map[string]float64{"grok": 86400})
	state.SetNow(func() float64 { return now })

	// No TTL for this platform: the zero is in memory only, nothing on disk.
	ephemeral := guards.NewQuotaState(path, nil)
	ephemeral.SetNow(func() float64 { return now })
	ephemeral.SetQuota("other", "", "u1", f64(0), "usd", nil)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a zero without ttl or reset must not be persisted: %v", err)
	}
	if !guards.QuotaBlocked(ephemeral, "other", "", "u1", nil) {
		t.Fatal("in-memory zero must still block this process")
	}

	state.SetQuota("grok", "", "walled", f64(0), "USD", nil)
	doc := readGuardDoc(t, path)
	quota, _ := doc["quota"].(map[string]any)
	row, _ := quota["grok:intl:walled"].(map[string]any)
	if row == nil {
		t.Fatalf("guard row missing: %v", doc)
	}
	if row["remaining"] != float64(0) || row["unit"] != "usd" || row["at"] != now {
		t.Fatalf("guard row: %v", row)
	}
	if _, hasReset := row["reset_at"]; hasReset {
		t.Fatalf("no refill stamp was named: %v", row)
	}
	if !guards.QuotaBlocked(state, "grok", "", "walled", nil) {
		t.Fatal("the persisted zero must block")
	}
	// A fresh process loads the row and keeps blocking.
	now += 3600
	restarted := guards.NewQuotaState(path, map[string]float64{"grok": 86400})
	restarted.SetNow(func() float64 { return now })
	if !guards.QuotaBlocked(restarted, "grok", "intl", "walled", nil) {
		t.Fatal("restart inside the TTL must keep the wall")
	}
	// A reading older than the TTL is no opinion: dropped on read.
	now += 86400
	if remaining, known := restarted.QuotaRemaining("grok", "intl", "walled"); known || remaining != 0 {
		t.Fatalf("stale reading must be unknown, got %v known=%v", remaining, known)
	}
	if guards.QuotaBlocked(restarted, "grok", "intl", "walled", nil) {
		t.Fatal("stale reading must not block")
	}
	// A late load drops rows past their TTL too.
	now += 86400
	late := guards.NewQuotaState(path, map[string]float64{"grok": 86400})
	late.SetNow(func() float64 { return now })
	if guards.QuotaBlocked(late, "grok", "intl", "walled", nil) {
		t.Fatal("a row already past its TTL must not load")
	}
}

func TestQuotaStateHealthyReadingRetiresTheOldWall(t *testing.T) {
	state := guards.NewQuotaState("", map[string]float64{"grok": 86400})
	now := 1_800_000_000.0
	state.SetNow(func() float64 { return now })
	state.SetQuota("grok", "intl", "a", f64(0), "usd", f64(now+120))
	if remaining, known := state.QuotaRemaining("grok", "intl", "a"); !known || remaining != 0 {
		t.Fatalf("recorded zero: %v %v", remaining, known)
	}
	if !guards.QuotaBlocked(state, "grok", "intl", "a", nil) {
		t.Fatal("zero must block before its refill stamp")
	}
	// The vendor's refill stamp ends the zero even before the TTL lapses.
	now += 121
	if _, known := state.QuotaRemaining("grok", "intl", "a"); known {
		t.Fatal("a zero past its refill stamp must read as unknown")
	}
	if guards.QuotaBlocked(state, "grok", "intl", "a", nil) {
		t.Fatal("a zero past its refill stamp must not block")
	}
	// A healthy reading retires the stale stamp so a later zero does not
	// inherit it.
	now += 10
	state.SetQuota("grok", "intl", "b", f64(0), "usd", f64(now+50))
	now += 1
	state.SetQuota("grok", "intl", "b", f64(12), "usd", nil)
	if guards.QuotaBlocked(state, "grok", "intl", "b", nil) {
		t.Fatal("a positive reading must not block (unit usd skips the credit floor)")
	}
	now += 100
	state.SetQuota("grok", "intl", "b", f64(0), "usd", nil)
	if remaining, known := state.QuotaRemaining("grok", "intl", "b"); !known || remaining != 0 {
		t.Fatalf("the fresh zero must not inherit b's retired stamp: %v %v", remaining, known)
	}
	now += 10
	if _, known := state.QuotaRemaining("grok", "intl", "b"); !known {
		t.Fatal("a fresh zero without a refill stamp must stay until its TTL")
	}
}

func TestQuotaStateUnitFloorAndClear(t *testing.T) {
	state := guards.NewQuotaState("", nil)
	// usd balances never meet the credit floor.
	state.SetQuota("trae", "intl", "u", f64(0.98), "usd", nil)
	if guards.QuotaBlocked(state, "trae", "intl", "u", f64(30)) {
		t.Fatal("0.98 usd must not be compared to a 30-credit floor")
	}
	// Credits do.
	state.SetQuota("qoder", "intl", "u", f64(12), "credits", nil)
	if !guards.QuotaBlocked(state, "qoder", "intl", "u", f64(30)) {
		t.Fatal("12 credits is below a floor of 30")
	}
	if guards.QuotaBlocked(state, "qoder", "intl", "u", nil) {
		t.Fatal("without a floor a positive balance is not blocked")
	}
	if state.QuotaUnit("qoder", "intl", "u") != "credits" {
		t.Fatalf("unit: %q", state.QuotaUnit("qoder", "intl", "u"))
	}
	if !state.ClearQuota("qoder", "intl", "u") {
		t.Fatal("clear must report the dropped row")
	}
	if state.ClearQuota("qoder", "intl", "u") {
		t.Fatal("clearing an absent row reports false")
	}
	if _, known := state.QuotaRemaining("qoder", "intl", "u"); known {
		t.Fatal("cleared row must be unknown")
	}
	if state.ReserveCredits("grok") != 0 {
		t.Fatal("the grok guard store carries no operator credit floor")
	}
}

// guards.json holds more than quota (legacy "bans"): writing a balance must
// keep the foreign section intact, and clearing must rewrite the file.
func TestQuotaStateKeepsOtherGuardSections(t *testing.T) {
	path := filepath.Join(t.TempDir(), "guards.json")
	original := `{"bans":{"grok:intl:bad":{"reason":"device banned","at":123}},"quota":{}}`
	if err := os.WriteFile(path, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	state := guards.NewQuotaState(path, map[string]float64{"grok": 86400})
	state.SetQuota("grok", "intl", "walled", f64(0), "usd", nil)
	doc := readGuardDoc(t, path)
	bans, _ := doc["bans"].(map[string]any)
	entry, _ := bans["grok:intl:bad"].(map[string]any)
	if entry == nil || entry["reason"] != "device banned" || entry["at"] != float64(123) {
		t.Fatalf("foreign bans section lost: %v", doc)
	}
	quota, _ := doc["quota"].(map[string]any)
	if _, present := quota["grok:intl:walled"]; !present {
		t.Fatalf("quota row missing: %v", doc)
	}
	// Clear rewrites the file without the row and still keeps bans.
	if !state.ClearQuota("grok", "intl", "walled") {
		t.Fatal("clear must drop the row")
	}
	doc = readGuardDoc(t, path)
	quota, _ = doc["quota"].(map[string]any)
	if len(quota) != 0 {
		t.Fatalf("cleared row still on disk: %v", quota)
	}
	if bans, _ := doc["bans"].(map[string]any); len(bans) != 1 {
		t.Fatalf("bans lost on clear: %v", doc)
	}
	// No temp file is left behind by the atomic write.
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("tmp file left behind: %v", err)
	}
}

func TestQuotaStateIsSafeUnderConcurrentUse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "guards.json")
	state := guards.NewQuotaState(path, map[string]float64{"grok": 86400})
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			uid := string(rune('a' + worker))
			for round := 0; round < 25; round++ {
				state.SetQuota("grok", "intl", uid, f64(0), "usd", nil)
				_ = guards.QuotaBlocked(state, "grok", "intl", uid, nil)
				_ = state.QuotaUnit("grok", "intl", uid)
			}
			state.ClearQuota("grok", "intl", uid)
		}(worker)
	}
	wg.Wait()
	doc := readGuardDoc(t, path)
	quota, _ := doc["quota"].(map[string]any)
	if len(quota) != 0 {
		t.Fatalf("rows after every clear: %v", quota)
	}
}
