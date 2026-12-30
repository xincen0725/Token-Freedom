package grok_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/grok"
	"github.com/xincen0725/token-freedom/internal/core/classify"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/guards"
)

// grokWallBody is the measured rolling-window free-usage wall.
const grokWallBody = `{"code":"subscription:free-usage-exhausted","error":"You've used all the included free usage for model grok-4.7 for now. Usage resets over a rolling 24-hour window"}`

func grokWallResp() *grok.Response {
	return &grok.Response{StatusCode: 429, Body: []byte(grokWallBody)}
}

func grokRateLimitResp() *grok.Response {
	return &grok.Response{StatusCode: 429, Body: []byte(`{"code":"rate_limited"}`)}
}

// dispatchAccount is a healthy ready row for the pool dispatcher tests.
func dispatchAccount(uid string) grok.Account {
	return grok.Account{
		UID: uid, AccessToken: "token-" + uid, UserID: uid, RefreshToken: "rt-" + uid,
		Enabled: true, ExpiresAt: nowSeconds() + 3600, AgentID: "agent-1",
	}
}

// newDispatcher builds a gateway-like dispatcher over a temp state file
// holding the given rows. Pacing waits are recorded, never slept.
func newDispatcher(t *testing.T, accounts ...grok.Account) (*grok.PoolDispatcher, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "grok", "state.json")
	pool := grok.NewPool(path)
	for _, account := range accounts {
		if err := pool.Upsert(account); err != nil {
			t.Fatalf("seed %s: %v", account.UID, err)
		}
	}
	dispatcher := grok.NewPoolDispatcher(pool)
	dispatcher.Policy = grok.PoolPolicy{Platform: "grok", Realm: "intl", MaxRPM: 30}
	dispatcher.Wait = func(float64) {}
	return dispatcher, path
}

func pickUIDs(t *testing.T, dispatcher *grok.PoolDispatcher, count int) []string {
	t.Helper()
	out := []string{}
	for index := 0; index < count; index++ {
		picked, err := dispatcher.Pick()
		if err != nil {
			t.Fatalf("pick %d: %v", index, err)
		}
		out = append(out, picked.UID)
	}
	return out
}

func persistedRow(t *testing.T, path, uid string) grok.Account {
	t.Helper()
	for _, row := range grok.NewPool(path).Accounts() {
		if row.UID == uid {
			return row
		}
	}
	t.Fatalf("row %q missing from %s", uid, path)
	return grok.Account{}
}

func collectDispatcher(dispatcher *grok.PoolDispatcher, request contracts.CanonicalRequest) ([]contracts.CanonicalEvent, error) {
	var events []contracts.CanonicalEvent
	err := dispatcher.Stream(request, func(event contracts.CanonicalEvent) error {
		events = append(events, event)
		return nil
	})
	return events, err
}

// Legacy test_the_pool_rotates_instead_of_always_serving_the_first: a second
// login has to actually serve turns; the cursor spreads the load.
func TestGrokPoolRotatesInsteadOfAlwaysServingTheFirst(t *testing.T) {
	dispatcher, _ := newDispatcher(t, dispatchAccount("a1"), dispatchAccount("a2"))
	got := pickUIDs(t, dispatcher, 4)
	want := []string{"a1", "a2", "a1", "a2"}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("rotation = %v, want %v", got, want)
		}
	}
	// The same rotation is what the wire sees: four turns alternate bearers.
	upstream := &scriptedGrok{gate: func(headers map[string]string, _ int) *grok.Response {
		return okGrok("hi")
	}}
	dispatcher.Transport = upstream
	for turn := 0; turn < 4; turn++ {
		events, err := collectDispatcher(dispatcher, grokRequest())
		if err != nil || !hasDelta(events, "hi") {
			t.Fatalf("turn %d: err=%v events=%v", turn, err, events)
		}
	}
	for index, wantAuth := range []string{"Bearer token-a1", "Bearer token-a2", "Bearer token-a1", "Bearer token-a2"} {
		if upstream.auth[index] != wantAuth {
			t.Fatalf("bearers = %v, want %s at %d", upstream.auth, wantAuth, index)
		}
	}
	if upstream.headers[1]["x-userid"] != "a2" {
		t.Fatalf("second turn must carry a2's billing identity: %v", upstream.headers[1])
	}
}

// Legacy test_a_disabled_account_is_skipped_by_the_rotation plus the revoked
// and token-less rows: none of them is ever handed out.
func TestGrokPoolSkipsDisabledRevokedAndTokenlessRows(t *testing.T) {
	disabled := dispatchAccount("off")
	disabled.Enabled = false
	revoked := dispatchAccount("revoked")
	revoked.RefreshRevoked = true
	revoked.RefreshRevokedAt = nowSeconds()
	tokenless := grok.Account{UID: "tokenless", Enabled: true}
	dispatcher, _ := newDispatcher(t, disabled, dispatchAccount("on1"), revoked, dispatchAccount("on2"), tokenless)
	seen := map[string]bool{}
	for _, uid := range pickUIDs(t, dispatcher, 6) {
		if uid == "off" || uid == "revoked" || uid == "tokenless" {
			t.Fatalf("unservable row %q was picked", uid)
		}
		seen[uid] = true
	}
	if len(seen) != 2 || !seen["on1"] || !seen["on2"] {
		t.Fatalf("picked: %v", seen)
	}
	if usable := dispatcher.UsableAccounts(); len(usable) != 2 || !usable["on1"] || !usable["on2"] {
		t.Fatalf("usable: %v", usable)
	}
}

// Legacy test_an_expired_account_is_still_pickable: the refresh token renews
// it before the first byte.
func TestGrokPoolKeepsAnExpiredRenewableAccountPickable(t *testing.T) {
	stale := dispatchAccount("stale")
	stale.ExpiresAt = 1.0
	dispatcher, _ := newDispatcher(t, stale)
	if got := pickUIDs(t, dispatcher, 1); got[0] != "stale" {
		t.Fatalf("picked %v", got)
	}
}

// Legacy test_a_tokenless_account_is_not_picked: nothing ready answers
// NoCapacity (503 no_capacity server_error), the message carries no reopen.
func TestGrokPoolWithNothingReadyAnswersNoCapacity(t *testing.T) {
	dispatcher, _ := newDispatcher(t, grok.Account{UID: "empty", Enabled: true})
	_, err := dispatcher.Pick()
	var noCapacity *grok.NoCapacityError
	if !errors.As(err, &noCapacity) {
		t.Fatalf("err = %T %v, want *NoCapacityError", err, err)
	}
	if !errors.Is(err, grok.ErrNoCapacity) {
		t.Fatalf("errors.Is(err, ErrNoCapacity) = false")
	}
	if err.Error() != "no grok account available" {
		t.Fatalf("message: %q", err.Error())
	}
	var wall *grok.QuotaExhausted
	if errors.As(err, &wall) {
		t.Fatal("an empty pool must not be reported as a quota wall")
	}
	// The same refusal through Stream.
	if _, streamErr := collectDispatcher(dispatcher, grokRequest()); !errors.As(streamErr, &noCapacity) {
		t.Fatalf("stream err = %T %v, want *NoCapacityError", streamErr, streamErr)
	}
}

// Legacy test_every_account_paused_answers_no_capacity_with_the_earliest_reopen
// and test_a_spent_quota_answers_429_with_the_reopen_not_503: every ready row
// walled answers QuotaExhausted carrying the EARLIEST reopen as an integer
// Retry-After, with the reopen named in the message.
func TestGrokPoolAllPausedAnswersQuotaExhaustedWithEarliestReopen(t *testing.T) {
	now := 1_800_000_000.0
	later := dispatchAccount("a")
	later.QuotaPausedUntil = now + 600
	sooner := dispatchAccount("b")
	sooner.QuotaPausedUntil = now + 300
	dispatcher, _ := newDispatcher(t, later, sooner)
	dispatcher.NowWall = func() float64 { return now }
	dispatcher.Paused = func(account *grok.Account) bool { return account.QuotaPausedUntil > now }

	_, err := dispatcher.Pick()
	var wall *grok.QuotaExhausted
	if !errors.As(err, &wall) {
		t.Fatalf("err = %T %v, want *QuotaExhausted", err, err)
	}
	if wall.RetryAfter < 200 || wall.RetryAfter > 301 {
		t.Fatalf("Retry-After = %v, want ~300 (the earliest reopen)", wall.RetryAfter)
	}
	if wall.Earliest != now+300 {
		t.Fatalf("Earliest = %v, want %v", wall.Earliest, now+300)
	}
	if wall.RetryAfter != float64(int(wall.RetryAfter)) {
		t.Fatalf("Retry-After must be a whole second count: %v", wall.RetryAfter)
	}
	message := err.Error()
	if !strings.Contains(message, "reopens around") || !strings.Contains(message, "UTC") {
		t.Fatalf("message: %q", message)
	}
	if !strings.Contains(message, "(rolling 24 h window)") {
		t.Fatalf("message: %q", message)
	}
	// Just before the earliest lapse the clamp keeps Retry-After positive;
	// after it, the row is picked again.
	now += 299.5
	_, err = dispatcher.Pick()
	if !errors.As(err, &wall) || wall.RetryAfter != 1 {
		t.Fatalf("clamped Retry-After = %+v (%v), want 1", wall, err)
	}
	now += 1
	got := pickUIDs(t, dispatcher, 1)
	if got[0] != "b" {
		t.Fatalf("after b's pause lapsed only b is usable: %v", got)
	}
}

// Legacy test_a_quota_paused_account_is_skipped_by_the_rotation.
func TestGrokPoolRotationSkipsPausedRows(t *testing.T) {
	walled := dispatchAccount("walled")
	walled.QuotaPausedUntil = nowSeconds() + 1800
	dispatcher, _ := newDispatcher(t, walled, dispatchAccount("free"))
	seen := map[string]bool{}
	for _, uid := range pickUIDs(t, dispatcher, 4) {
		seen[uid] = true
	}
	if len(seen) != 1 || !seen["free"] {
		t.Fatalf("served: %v", seen)
	}
}

// Legacy test_a_walled_account_parks_and_the_turn_rotates: the 429 wall
// parks the account that hit it, persists the pause, leaves the sibling
// clean, and the same turn is served by the sibling.
func TestGrokPoolWalledAccountParksAndTheTurnRotates(t *testing.T) {
	dispatcher, path := newDispatcher(t, dispatchAccount("uid-1"), dispatchAccount("uid-2"))
	upstream := &scriptedGrok{gate: func(headers map[string]string, _ int) *grok.Response {
		if headers["x-userid"] == "uid-1" {
			return grokWallResp()
		}
		return okGrok("hi")
	}}
	dispatcher.Transport = upstream

	events, err := collectDispatcher(dispatcher, grokRequest())
	if err != nil {
		t.Fatalf("turn after rotation: %v", err)
	}
	if !hasDelta(events, "hi") {
		t.Fatalf("events: %v", events)
	}
	if upstream.calls != 2 {
		t.Fatalf("upstream calls = %d, want 2 (wall on uid-1, served by uid-2)", upstream.calls)
	}
	if upstream.auth[0] != "Bearer token-uid-1" || upstream.auth[1] != "Bearer token-uid-2" {
		t.Fatalf("bearers: %v", upstream.auth)
	}
	// Parked in memory...
	if usable := dispatcher.UsableAccounts(); len(usable) != 1 || !usable["uid-2"] {
		t.Fatalf("usable after park: %v", usable)
	}
	// ...persisted (a restart hands the wall back otherwise)...
	parked := persistedRow(t, path, "uid-1")
	if parked.QuotaPausedUntil <= nowSeconds()+1700 || parked.QuotaPausedUntil > nowSeconds()+1900 {
		t.Fatalf("uid-1 pause stamp = %v, want ~now+1800", parked.QuotaPausedUntil)
	}
	if sibling := persistedRow(t, path, "uid-2"); sibling.QuotaPausedUntil != 0 {
		t.Fatalf("uid-2 must stay clean: %+v", sibling)
	}
	// ...and the next turn starts at the sibling (cursor moved past uid-1,
	// and uid-1 is skipped regardless).
	next := pickUIDs(t, dispatcher, 3)
	for _, uid := range next {
		if uid != "uid-2" {
			t.Fatalf("parked account picked again: %v", next)
		}
	}
	// A fresh dispatcher over the same file (restart) also skips uid-1.
	restarted := grok.NewPoolDispatcher(grok.NewPool(path))
	restarted.Wait = func(float64) {}
	restarted.Policy = grok.PoolPolicy{Platform: "grok", Realm: "intl", MaxRPM: 30}
	for index := 0; index < 3; index++ {
		picked, err := restarted.Pick()
		if err != nil || picked.UID != "uid-2" {
			t.Fatalf("restart pick %d: %v %v", index, picked, err)
		}
	}
}

// Pinned-turn equivalent in Go: a pool whose only seat hits the wall parks
// it and surfaces the wall itself (there is no sibling to hand the turn to;
// the console test button pins a row by sending a one-row pool).
func TestGrokPoolSingleAccountWallParksAndSurfaces(t *testing.T) {
	dispatcher, path := newDispatcher(t, dispatchAccount("only"))
	upstream := &scriptedGrok{replies: []*grok.Response{grokWallResp()}}
	dispatcher.Transport = upstream
	_, err := collectDispatcher(dispatcher, grokRequest())
	var upstreamErr *grok.UpstreamError
	if !errors.As(err, &upstreamErr) {
		t.Fatalf("err = %T %v, want *UpstreamError", err, err)
	}
	if upstreamErr.Status != 402 || upstreamErr.Code != "quota_exhausted" || upstreamErr.Type != "quota_error" {
		t.Fatalf("envelope: %d %s %s", upstreamErr.Status, upstreamErr.Code, upstreamErr.Type)
	}
	if upstream.calls != 1 {
		t.Fatalf("calls = %d, want 1", upstream.calls)
	}
	if persistedRow(t, path, "only").QuotaPausedUntil <= nowSeconds() {
		t.Fatal("the walled account must stay parked")
	}
}

// Legacy test_the_last_wall_of_the_day_surfaces_to_the_client: when every
// account is walled the client gets the wall error itself (the upstream
// error object, not a synthesized pool refusal), and all accounts are parked.
func TestGrokPoolLastWallOfTheDaySurfacesTheUpstreamError(t *testing.T) {
	dispatcher, path := newDispatcher(t, dispatchAccount("uid-1"), dispatchAccount("uid-2"))
	upstream := &scriptedGrok{gate: func(map[string]string, int) *grok.Response { return grokWallResp() }}
	dispatcher.Transport = upstream
	_, err := collectDispatcher(dispatcher, grokRequest())
	var upstreamErr *grok.UpstreamError
	if !errors.As(err, &upstreamErr) {
		t.Fatalf("err = %T %v, want the wall *UpstreamError", err, err)
	}
	// The raw wall is the adapter's own 402 quota_exhausted quota_error, with
	// the classified decision attached (quota_reset: the route does not
	// retry and never cools the whole provider for one login's budget).
	if upstreamErr.Status != 402 || upstreamErr.Code != "quota_exhausted" || upstreamErr.Type != "quota_error" {
		t.Fatalf("envelope: %d %s %s", upstreamErr.Status, upstreamErr.Code, upstreamErr.Type)
	}
	if upstreamErr.Decision == nil || upstreamErr.Decision.ErrorClass != classify.ClassQuota || upstreamErr.Decision.Action != classify.ActionQuotaReset {
		t.Fatalf("decision: %+v", upstreamErr.Decision)
	}
	if !strings.HasPrefix(upstreamErr.Message, `grok HTTP 429: {"code":"subscription:free-usage-exhausted"`) {
		t.Fatalf("message: %q", upstreamErr.Message)
	}
	if upstream.calls != 2 {
		t.Fatalf("calls = %d, want 2 (one wall each)", upstream.calls)
	}
	for _, uid := range []string{"uid-1", "uid-2"} {
		if persistedRow(t, path, uid).QuotaPausedUntil <= nowSeconds() {
			t.Fatalf("%s not parked on disk", uid)
		}
	}
	if len(dispatcher.UsableAccounts()) != 0 {
		t.Fatalf("usable after every wall: %v", dispatcher.UsableAccounts())
	}
	// A new turn now has every ready row paused: the pool refusal, not a hang.
	_, err = dispatcher.Pick()
	var wall *grok.QuotaExhausted
	if !errors.As(err, &wall) || wall.RetryAfter <= 0 {
		t.Fatalf("all-paused pick: %T %v", err, err)
	}
}

// Legacy test_a_plain_rate_limit_does_not_park_the_account: a burst 429 is
// not a wall; the account stays in rotation and the next turn reuses it.
func TestGrokPoolPlainRateLimitDoesNotPark(t *testing.T) {
	dispatcher, path := newDispatcher(t, dispatchAccount("uid-1"))
	upstream := &scriptedGrok{replies: []*grok.Response{grokRateLimitResp(), okGrok("later")}}
	dispatcher.Transport = upstream
	_, err := collectDispatcher(dispatcher, grokRequest())
	var upstreamErr *grok.UpstreamError
	if !errors.As(err, &upstreamErr) || upstreamErr.Code != "rate_limited" || upstreamErr.Status != 429 {
		t.Fatalf("err = %T %+v, want 429 rate_limited", err, err)
	}
	if upstreamErr.Decision == nil || upstreamErr.Decision.Action != classify.ActionCooldown {
		t.Fatalf("decision: %+v", upstreamErr.Decision)
	}
	if upstream.calls != 1 {
		t.Fatalf("calls = %d, want 1 (a plain rate limit never rotates)", upstream.calls)
	}
	if persistedRow(t, path, "uid-1").QuotaPausedUntil != 0 {
		t.Fatal("a plain rate limit must not park the account on disk")
	}
	events, err := collectDispatcher(dispatcher, grokRequest())
	if err != nil || !hasDelta(events, "later") {
		t.Fatalf("next turn: err=%v events=%v", err, events)
	}
	if upstream.auth[1] != "Bearer token-uid-1" {
		t.Fatalf("the same account serves the next turn: %v", upstream.auth)
	}
}

// Legacy _gate: each account is paced on its own window of 60 / max_rpm
// seconds; a first request never waits and one account's window never
// throttles another.
func TestGrokPoolGatePacesEachAccountIndependently(t *testing.T) {
	dispatcher, _ := newDispatcher(t, dispatchAccount("a1"), dispatchAccount("a2"))
	now := 100.0
	var waits []float64
	dispatcher.NowMono = func() float64 { return now }
	dispatcher.Wait = func(seconds float64) {
		waits = append(waits, seconds)
		now += seconds
	}
	// MaxRPM 30 -> 2 s between starts of one account.
	dispatcher.Gate("a1")
	if len(waits) != 0 {
		t.Fatalf("first request waited: %v", waits)
	}
	now = 100.5
	dispatcher.Gate("a2") // another account's window is untouched
	if len(waits) != 0 {
		t.Fatalf("another account was throttled: %v", waits)
	}
	dispatcher.Gate("a1") // 0.5 s after its start: 1.5 s still owed
	if len(waits) != 1 || waits[0] < 1.49 || waits[0] > 1.51 {
		t.Fatalf("waits = %v, want one 1.5 s wait", waits)
	}
	// The slot was reserved at its actual start (102.0), so the next call
	// on a1 at 102.0 waits the full 2 s again.
	dispatcher.Gate("a1")
	if len(waits) != 2 || waits[1] < 1.99 || waits[1] > 2.01 {
		t.Fatalf("waits = %v, want a second 2 s wait", waits)
	}
	// a2 is still at 100.5: at 104 it is past its window, no wait.
	now = 104
	dispatcher.Gate("a2")
	if len(waits) != 2 {
		t.Fatalf("a2 waited: %v", waits)
	}
}

// The interval follows the provider's max_rpm (legacy 60 / max(1, int)).
func TestGrokPoolGateIntervalFollowsMaxRPM(t *testing.T) {
	for _, tc := range []struct {
		maxRPM int
		want   float64
	}{{0, 2.0}, {30, 2.0}, {6, 10.0}, {1, 60.0}, {120, 0.5}} {
		dispatcher, _ := newDispatcher(t, dispatchAccount("a1"))
		dispatcher.Policy.MaxRPM = tc.maxRPM
		now := 500.0
		var waited []float64
		dispatcher.NowMono = func() float64 { return now }
		dispatcher.Wait = func(seconds float64) {
			waited = append(waited, seconds)
			now += seconds
		}
		dispatcher.Gate("a1")
		dispatcher.Gate("a1")
		if len(waited) != 1 || waited[0] < tc.want-1e-9 || waited[0] > tc.want+1e-9 {
			t.Fatalf("max_rpm %d: waited %v, want %v", tc.maxRPM, waited, tc.want)
		}
	}
}

// Legacy test_a_parked_account_stays_blocked_past_the_thirty_minute_probe:
// the 30 min pause is a probe horizon; the guard-store wall (balance 0 in
// usd, platform TTL) keeps the spent login out of rotation for the whole
// rolling window, then lets it back in when the reading goes stale.
func TestGrokPoolParkStaysBlockedPastTheProbeHorizon(t *testing.T) {
	dispatcher, path := newDispatcher(t, dispatchAccount("walled"), dispatchAccount("free"))
	now := nowSeconds()
	dispatcher.NowWall = func() float64 { return now }
	dispatcher.Paused = func(account *grok.Account) bool { return account.QuotaPausedUntil > now }
	guardsPath := filepath.Join(t.TempDir(), "state", "guards.json")
	quota := guards.NewQuotaState(guardsPath, map[string]float64{"grok": 86400.0})
	quota.SetNow(func() float64 { return now })
	dispatcher.Quota = quota

	picked, err := dispatcher.Pick()
	if err != nil || picked.UID != "walled" {
		t.Fatalf("first pick: %v %v", picked, err)
	}
	until := dispatcher.Park(picked)
	if until != now+1800 {
		t.Fatalf("park stamp = %v, want %v", until, now+1800)
	}
	// The wall was written to the shared guard store: balance 0, unit usd.
	raw, readErr := os.ReadFile(guardsPath)
	if readErr != nil {
		t.Fatalf("guards.json not written: %v", readErr)
	}
	var doc struct {
		Quota map[string]map[string]any `json:"quota"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		t.Fatalf("guards.json unreadable: %s", raw)
	}
	row := doc.Quota["grok:intl:walled"]
	if row == nil || row["remaining"] != float64(0) || row["unit"] != "usd" {
		t.Fatalf("guard row: %s", raw)
	}
	// 31 minutes later the 30 min probe stamp has lapsed...
	now += 31 * 60
	if dispatcher.Paused(picked) {
		t.Fatal("probe stamp should have lapsed")
	}
	if got := persistedRow(t, path, "walled"); got.QuotaPausedUntil != until {
		t.Fatalf("disk stamp changed: %v", got.QuotaPausedUntil)
	}
	// ...but the guard store still holds the wall: the spent login is never
	// picked again, across many turns.
	for _, uid := range pickUIDs(t, dispatcher, 5) {
		if uid != "free" {
			t.Fatalf("walled account picked inside its TTL: %s", uid)
		}
	}
	if guarded := guards.QuotaBlocked(quota, "grok", "intl", "walled", nil); !guarded {
		t.Fatal("guard store must still block the walled account")
	}
	// Once the 24 h TTL has passed since the reading, the stale zero is no
	// opinion and the account re-enters rotation.
	now += 86400
	if guards.QuotaBlocked(quota, "grok", "intl", "walled", nil) {
		t.Fatal("stale guard reading must not block")
	}
	seen := map[string]bool{}
	for _, uid := range pickUIDs(t, dispatcher, 4) {
		seen[uid] = true
	}
	if !seen["walled"] || !seen["free"] {
		t.Fatalf("after TTL both rows rotate: %v", seen)
	}
}

// A guarded balance blocks the pick even when the row itself carries no
// pause stamp; with every row blocked that way the answer is the wall with
// no Retry-After (unknown reopen), not NoCapacity.
func TestGrokPoolGuardBlockedRowsAnswerTheWallWithUnknownReopen(t *testing.T) {
	dispatcher, _ := newDispatcher(t, dispatchAccount("a"), dispatchAccount("b"))
	quota := guards.NewQuotaState(filepath.Join(t.TempDir(), "guards.json"), map[string]float64{"grok": 3600})
	dispatcher.Quota = quota
	zero := 0.0
	quota.SetQuota("grok", "", "a", &zero, "usd", nil)
	if got := pickUIDs(t, dispatcher, 3); got[0] != "b" || got[1] != "b" || got[2] != "b" {
		t.Fatalf("guarded row served: %v", got)
	}
	quota.SetQuota("grok", "", "b", &zero, "usd", nil)
	_, err := dispatcher.Pick()
	var wall *grok.QuotaExhausted
	if !errors.As(err, &wall) {
		t.Fatalf("err = %T %v, want *QuotaExhausted", err, err)
	}
	if wall.RetryAfter != 0 || wall.Earliest != 0 {
		t.Fatalf("unknown reopen must carry no Retry-After: %+v", wall)
	}
	if !strings.Contains(wall.Error(), "reopens around unknown") {
		t.Fatalf("message: %q", wall.Error())
	}
	// Realm folds to intl in the guard key: the same zero recorded under
	// the explicit intl realm blocks too.
	quota2 := guards.NewQuotaState("", nil)
	dispatcher.Quota = quota2
	quota2.SetQuota("grok", "intl", "a", &zero, "usd", nil)
	quota2.SetQuota("grok", "intl", "b", &zero, "usd", nil)
	_, err = dispatcher.Pick()
	if !errors.As(err, &wall) || wall.RetryAfter != 0 {
		t.Fatalf("realm-folded guard should block: %T %v", err, err)
	}
}

// Renewal runs through whichever live seat the dispatcher picked: the
// dispatcher's Client view carries the exchange, the pool and the live row,
// so a pre-turn renewal rotates the picked login in place and writes the
// pair back to the shared file without touching the sibling.
func TestGrokPoolRenewalRotatesThePickedLiveRow(t *testing.T) {
	stale := dispatchAccount("a1")
	stale.ExpiresAt = nowSeconds() - 60
	dispatcher, path := newDispatcher(t, stale, dispatchAccount("a2"))
	exchanges := 0
	dispatcher.Exchange = exchangeFunc(func(form map[string]string) (*grok.ExchangeResult, error) {
		exchanges++
		if form["refresh_token"] != "rt-a1" {
			t.Errorf("refresh token: %v", form)
		}
		return tokenResult("at-new", "rt-a1-new"), nil
	})
	upstream := &scriptedGrok{gate: func(headers map[string]string, _ int) *grok.Response {
		if headers["authorization"] == "Bearer at-new" {
			return okGrok("renewed")
		}
		return grok401()
	}}
	dispatcher.Transport = upstream
	events, err := collectDispatcher(dispatcher, grokRequest())
	if err != nil || !hasDelta(events, "renewed") {
		t.Fatalf("err=%v events=%v", err, events)
	}
	if exchanges != 1 || upstream.calls != 1 {
		t.Fatalf("exchanges=%d calls=%d, want 1 and 1", exchanges, upstream.calls)
	}
	rotated := persistedRow(t, path, "a1")
	if rotated.AccessToken != "at-new" || rotated.RefreshToken != "rt-a1-new" || rotated.ExpiresAt <= nowSeconds() {
		t.Fatalf("rotated row: %+v", rotated)
	}
	if sibling := persistedRow(t, path, "a2"); sibling.AccessToken != "token-a2" || sibling.RefreshToken != "rt-a2" {
		t.Fatalf("sibling rewritten: %+v", sibling)
	}
}

// A park merges the wall stamp into the file as it is on disk: rows written
// by another process (here: a concurrent file edit adding a new login and
// rotating a sibling) are not lost when the dispatcher persists the pause.
func TestGrokPoolParkMergesWithRowsWrittenBySomeoneElse(t *testing.T) {
	dispatcher, path := newDispatcher(t, dispatchAccount("a1"), dispatchAccount("a2"))
	// Another process adds a3 and rotates a2 on disk behind the pool's back.
	other := grok.NewPool(path)
	rows := other.Accounts()
	for index := range rows {
		if rows[index].UID == "a2" {
			rows[index].AccessToken = "rotated-by-other"
		}
	}
	for _, row := range rows {
		if err := other.Upsert(row); err != nil {
			t.Fatal(err)
		}
	}
	added := dispatchAccount("a3")
	if err := other.Upsert(added); err != nil {
		t.Fatal(err)
	}
	picked, err := dispatcher.Pick()
	if err != nil || picked.UID != "a1" {
		t.Fatalf("pick: %v %v", picked, err)
	}
	dispatcher.Park(picked)
	reloaded := map[string]grok.Account{}
	for _, row := range grok.NewPool(path).Accounts() {
		reloaded[row.UID] = row
	}
	if len(reloaded) != 3 {
		t.Fatalf("rows after park: %d (%v)", len(reloaded), reloaded)
	}
	if reloaded["a1"].QuotaPausedUntil <= nowSeconds() {
		t.Fatalf("a1 not parked: %+v", reloaded["a1"])
	}
	if reloaded["a2"].AccessToken != "rotated-by-other" {
		t.Fatalf("a2's rotation by another writer was overwritten: %+v", reloaded["a2"])
	}
	if reloaded["a3"].AccessToken != "token-a3" {
		t.Fatalf("a3 added by another writer was lost: %+v", reloaded["a3"])
	}
}

// Concurrent turns over the same dispatcher stay safe (run under -race):
// every pick is one of the live rows, and every turn is served.
func TestGrokPoolIsSafeUnderConcurrentTurns(t *testing.T) {
	dispatcher, _ := newDispatcher(t, dispatchAccount("a1"), dispatchAccount("a2"), dispatchAccount("a3"))
	upstream := &scriptedGrok{gate: func(map[string]string, int) *grok.Response { return okGrok("hi") }}
	dispatcher.Transport = upstream
	var wg sync.WaitGroup
	for worker := 0; worker < 12; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for turn := 0; turn < 4; turn++ {
				if _, err := collectDispatcher(dispatcher, grokRequest()); err != nil {
					t.Errorf("turn: %v", err)
					return
				}
				_ = dispatcher.UsableAccounts()
			}
		}()
	}
	wg.Wait()
	if upstream.calls != 48 {
		t.Fatalf("upstream calls = %d, want 48", upstream.calls)
	}
	served := map[string]int{}
	for _, auth := range upstream.auth {
		served[auth]++
	}
	if len(served) != 3 || served["Bearer token-a1"] != 16 || served["Bearer token-a2"] != 16 || served["Bearer token-a3"] != 16 {
		t.Fatalf("served distribution: %v", served)
	}
}
