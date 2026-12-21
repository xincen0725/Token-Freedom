package minimax_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/minimax"
)

// Legacy test_claim_result_two_means_already_not_newly_earned.
func TestClaimResultTwoMeansAlreadyNotNewlyEarned(t *testing.T) {
	if minimax.ClaimAlready != 2 {
		t.Errorf("CLAIM_ALREADY: %d", minimax.ClaimAlready)
	}
}

// Legacy test_day_status_three_means_claimed.
func TestDayStatusThreeMeansClaimed(t *testing.T) {
	if minimax.DayUpcoming != 1 || minimax.DayClaimable != 2 ||
		minimax.DayClaimed != 3 || minimax.DayDisabled != 4 {
		t.Error("day-status enum drifted from the client's own values")
	}
}

// Legacy test_window_opens_after_the_daily_rollover: only after 00:05
// UTC+8.
func TestWindowOpensAfterTheDailyRollover(t *testing.T) {
	state := map[string]any{}
	before := time.Date(2026, 12, 22, 0, 3, 0, 0, time.FixedZone("UTC+8", 8*3600))
	if minimax.ShouldRunToday(state, before) {
		t.Error("00:03 must be before the window opens")
	}
	after := time.Date(2026, 12, 22, 0, 5, 0, 0, time.FixedZone("UTC+8", 8*3600))
	if !minimax.ShouldRunToday(state, after) {
		t.Error("00:05 must be inside the window")
	}
}

// Legacy test_a_marked_day_does_not_run_again.
func TestAMarkedDayDoesNotRunAgain(t *testing.T) {
	now := time.Date(2026, 12, 22, 9, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	state := map[string]any{"last_date": "2026-12-22"}
	if minimax.ShouldRunToday(state, now) {
		t.Error("a marked day must not run again")
	}
	state = map[string]any{"last_date": "2026-12-21"}
	if !minimax.ShouldRunToday(state, now) {
		t.Error("a new day must run")
	}
}

// Legacy test_state_round_trips / test_missing_state_is_empty /
// test_corrupt_state_does_not_raise.
func TestCheckinStateRoundTrips(t *testing.T) {
	dir := t.TempDir()
	state := map[string]any{"last_date": "2026-12-22", "last_ok": true}
	if err := minimax.SaveCheckinState(dir, state); err != nil {
		t.Fatalf("save: %v", err)
	}
	loaded := minimax.LoadCheckinState(dir)
	if loaded["last_date"] != "2026-12-22" {
		t.Errorf("round trip: %v", loaded)
	}
	empty := minimax.LoadCheckinState(t.TempDir())
	if len(empty) != 0 {
		t.Errorf("missing state: %v", empty)
	}
	// Corrupt bytes must not raise.
	corrupt := t.TempDir()
	os.MkdirAll(filepath.Join(corrupt, "checkin"), 0o755)
	os.WriteFile(filepath.Join(corrupt, "checkin", "state.json"), []byte("{not json"), 0o644)
	if got := minimax.LoadCheckinState(corrupt); len(got) != 0 {
		t.Errorf("corrupt state: %v", got)
	}
}

// Legacy test_mark_done_records_the_result.
func TestMarkDoneRecordsTheResult(t *testing.T) {
	now := time.Date(2026, 12, 22, 9, 30, 45, 0, time.FixedZone("UTC+8", 8*3600))
	result := minimax.CheckinResult{
		OK: true, Message: "claimed=1", Claimed: []string{"a1"},
		Earned: 12, NextAt: "2026-12-23 00:00:00",
	}
	marked := minimax.MarkCheckinDone(map[string]any{}, result, now)
	if marked["last_date"] != "2026-12-22" {
		t.Errorf("last_date: %v", marked["last_date"])
	}
	if marked["last_run_at"] != "2026-12-22 09:30:45" {
		t.Errorf("last_run_at: %v", marked["last_run_at"])
	}
	if marked["last_ok"] != true || marked["last_earned"] != 12 {
		t.Errorf("ok/earned: %v", marked)
	}
}

// Legacy test_log_appends_and_reads_newest_first /
// test_log_skips_corrupt_lines / test_log_respects_the_limit.
func TestCheckinLogAppendAndRead(t *testing.T) {
	dir := t.TempDir()
	for index := 0; index < 5; index++ {
		_ = minimax.AppendCheckinLog(dir, map[string]any{
			"at": "2026-12-22 09:00:0" + itoaC(index),
			"n":  index,
		})
	}
	// append a corrupt raw line
	logPath := filepath.Join(dir, "checkin", "log.jsonl")
	file, _ := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o644)
	file.WriteString("{not json\n")
	file.Close()
	entries := minimax.ReadCheckinLog(dir, 3)
	if len(entries) != 3 {
		t.Fatalf("limit: %d", len(entries))
	}
	// Newest first: the last valid entry is n=4.
	if entries[0]["n"] != 4.0 {
		t.Errorf("newest first: %v", entries[0])
	}
}

// Legacy test_one_account_failing_does_not_stop_the_others and
// test_all_failing_keeps_the_day_open, folded into one fake.
func TestCheckinPassIndependentAccounts(t *testing.T) {
	now := time.Date(2026, 12, 22, 9, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	client := &fakeSigninClient{
		status: map[string]map[string]any{
			"a1": {"ok": true},
			"a2": {"ok": false, "reason": "cookie"},
			"a3": {"ok": true, "days": []any{map[string]any{"is_today": true, "status": 3}}},
		},
		claim: map[string]map[string]any{
			"a1": {"ok": true, "points": 5, "day_no": 2, "claim_result": "1"},
		},
	}
	result := minimax.RunCheckinPass(client, "", t.TempDir(), now)
	if !result.OK {
		t.Fatalf("pass must succeed: %+v", result)
	}
	if len(result.Claimed) != 1 || result.Claimed[0] != "a1" {
		t.Errorf("claimed: %v", result.Claimed)
	}
	if result.Earned != 5 {
		t.Errorf("earned: %d", result.Earned)
	}
	if len(result.Already) != 1 || result.Already[0] != "a3" {
		t.Errorf("already: %v", result.Already)
	}
	if len(result.Failed) != 1 || result.Failed[0] != "a2: cookie" {
		t.Errorf("failed: %v", result.Failed)
	}
	// A claimed day skips without a claim call.
	if client.claimCalls != 1 {
		t.Errorf("claim calls: %d", client.claimCalls)
	}
	// All failing keeps the day open (ok=false).
	allFail := &fakeSigninClient{
		status: map[string]map[string]any{
			"a1": {"ok": false, "reason": "network"},
		},
	}
	failedResult := minimax.RunCheckinPass(allFail, "", t.TempDir(), now)
	if failedResult.OK {
		t.Error("all-failing must stay retryable")
	}
}

// Legacy test_a_uid_narrows_the_pass_to_that_account and
// test_an_unknown_uid_is_reported_not_silently_empty.
func TestCheckinUIDNarrowsThePass(t *testing.T) {
	now := time.Date(2026, 12, 22, 9, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	client := &fakeSigninClient{
		status: map[string]map[string]any{
			"a1": {"ok": true},
		},
		claim: map[string]map[string]any{
			"a1": {"ok": true, "points": 1},
		},
	}
	result := minimax.RunCheckinPass(client, "a1", t.TempDir(), now)
	if !result.OK {
		t.Fatalf("single account pass: %+v", result)
	}
	unknown := minimax.RunCheckinPass(client, "nope", t.TempDir(), now)
	if unknown.OK || unknown.Message == "" {
		t.Errorf("unknown uid: %+v", unknown)
	}
}

// A single-account pass does not mark the day: a whole-platform marker
// must not be earned by one row.
func TestASingleAccountPassDoesNotMarkTheDay(t *testing.T) {
	// MarkCheckinDone is only ever called by the scheduler's
	// run-and-mark for whole-platform passes; the pass function itself
	// never writes state, which is the ported contract.
	dir := t.TempDir()
	now := time.Date(2026, 12, 22, 9, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	client := &fakeSigninClient{
		status: map[string]map[string]any{"a1": {"ok": true}},
		claim:  map[string]map[string]any{"a1": {"ok": true, "points": 1}},
	}
	_ = minimax.RunCheckinPass(client, "a1", dir, now)
	state := minimax.LoadCheckinState(dir)
	if state["last_date"] != nil {
		t.Error("a narrowed pass must not mark the day")
	}
}

// TodayIsDone reads the day status authority.
func TestTodayClaimedIsDetectedFromTheDayStatus(t *testing.T) {
	panel := map[string]any{
		"days": []any{
			map[string]any{"is_today": false, "status": 3},
			map[string]any{"is_today": true, "status": 2},
		},
	}
	if minimax.TodayIsDone(panel) {
		t.Error("status 2 is claimable, not done")
	}
	panel["days"] = []any{
		map[string]any{"is_today": false, "status": 1},
		map[string]any{"is_today": true, "status": 3},
	}
	if !minimax.TodayIsDone(panel) {
		t.Error("status 3 is claimed")
	}
	// No today entry: not done, so a claim is still attempted.
	panel["days"] = []any{map[string]any{"is_today": false, "status": 3}}
	if minimax.TodayIsDone(panel) {
		t.Error("no today entry must not skip the claim")
	}
}

// Legacy test_next_window_is_ten_utc8 (via the stamp formatter).
func TestNextCheckinWindowIsUTC8(t *testing.T) {
	// 1735689600000 = 2025-01-01 00:00:00 UTC = 08:00 UTC+8.
	stamp := minimax.NextCheckinWindow(1735689600000)
	if stamp != "2025-01-01 08:00:00" {
		t.Errorf("window: %s", stamp)
	}
	if got := minimax.NextCheckinWindow(0); got != "" {
		t.Errorf("absent stamp: %q", got)
	}
}

type fakeSigninClient struct {
	status     map[string]map[string]any
	claim      map[string]map[string]any
	claimCalls int
}

func (f *fakeSigninClient) Accounts() []minimax.AccountRecord {
	out := []minimax.AccountRecord{}
	for uid := range f.status {
		out = append(out, minimax.AccountRecord{UID: uid})
	}
	return out
}

func (f *fakeSigninClient) SigninStatus(account minimax.AccountRecord) (map[string]any, error) {
	if panel, ok := f.status[account.UID]; ok {
		return panel, nil
	}
	return map[string]any{"ok": false, "reason": "status unavailable"}, nil
}

func (f *fakeSigninClient) SigninClaim(account minimax.AccountRecord) (map[string]any, error) {
	f.claimCalls++
	if claim, ok := f.claim[account.UID]; ok {
		return claim, nil
	}
	return map[string]any{"ok": false, "reason": "claim refused"}, nil
}

func itoaC(value int) string {
	if value == 0 {
		return "0"
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}
