package service

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/codearts"
)

// fastCodeartsSeats shrinks the codearts seat wait for the duration of one
// test so a saturated account answers PoolBusy without a five-second wait.
func fastCodeartsSeats(t *testing.T) {
	t.Helper()
	previous := CodeartsSeatWait
	CodeartsSeatWait = 30 * time.Millisecond
	t.Cleanup(func() { CodeartsSeatWait = previous })
}

// blockedCodeartsSeats occupies every seat of one account in the registry's
// pool dispatcher (or bundle table) and returns the seat so the test can
// release it.
func blockCodeartsPoolSeats(t *testing.T, registry *Registry, accountID string) *codearts.Seat {
	t.Helper()
	dispatcher := registry.codeartsDispatcher(&registry.Config[0])
	if dispatcher == nil {
		t.Fatal("dispatcher must exist for a state-file provider")
	}
	seat := dispatcher.Seats.For(accountID)
	for index := 0; index < codearts.MaxSessions; index++ {
		if !seat.Take() {
			t.Fatalf("could not occupy seat %d of %s", index, accountID)
		}
	}
	return seat
}

// TestCodeArtsRouteSaturatedSeatAnswersPoolBusyWithoutUpstream: the picked
// account's seat budget is spent by other traffic. Legacy _stream_one waits
// for a seat and then raises PoolBusy (429 pool_busy rate_limit_error,
// Retry-After 5, message 并发已满（2/2）); stream() re-raises it without
// rotating or parking. The route presents it through api_error_for_event as
// 502 pool_busy upstream_error; the sibling is untouched on the wire and
// nothing is parked.
func TestCodeArtsRouteSaturatedSeatAnswersPoolBusyWithoutUpstream(t *testing.T) {
	fastCodeartsSeats(t)
	upstream := &codeartsPoolScript{script: map[string][]nativeReply{
		"AKA": {{status: 200, body: codeartsPoolSSE("should-not-run")}},
		"AKB": {{status: 200, body: codeartsPoolSSE("sibling-unused")}},
	}, used: map[string]int{}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	statePath := writeCodeartsState(t, codeartsPoolAccount("acct-a", "AKA"), codeartsPoolAccount("acct-b", "AKB"))
	registry := codeartsPoolRegistry(t, "codearts-pool-seatbusy", server.URL)
	seat := blockCodeartsPoolSeats(t, registry, "acct-a")

	status, err, frames := forwardNative(t, registry, "GLM-5.2", "GLM-5.2")
	if err == nil || frames != "" {
		t.Fatalf("expected PoolBusy; status=%d frames=%q err=%v", status, frames, err)
	}
	var refusal *RefusalError
	if errors.As(err, &refusal) {
		t.Fatalf("PoolBusy is not a RefusalError: %+v", refusal)
	}
	var typed *codearts.UpstreamError
	if !errors.As(err, &typed) {
		t.Fatalf("err = %T %v, want *codearts.UpstreamError", err, err)
	}
	if typed.Status != 429 || typed.Code != "pool_busy" || typed.Type != "rate_limit_error" {
		t.Fatalf("adapter-layer envelope: %+v", typed)
	}
	if typed.Message != "CodeArts 账号并发已满（2/2），请稍后重试" {
		t.Fatalf("message = %q", typed.Message)
	}
	if typed.Headers["Retry-After"] != "5" || typed.Decision != nil {
		t.Fatalf("headers=%v decision=%v, want Retry-After 5 and no decision", typed.Headers, typed.Decision)
	}
	if status != 429 {
		t.Fatalf("service status = %d, want the adapter's 429 (legacy exc.status_code)", status)
	}
	presented := PresentError(err)
	if presented.Status != 502 || presented.Code != "pool_busy" || presented.Type != "upstream_error" {
		t.Fatalf("presented %d/%s/%s (%s)", presented.Status, presented.Code, presented.Type, presented.Message)
	}
	if presented.Message != "CodeArts 账号并发已满（2/2），请稍后重试" {
		t.Fatalf("presented message: %q", presented.Message)
	}
	if calls, auth := upstream.snapshot(); calls != 0 || len(auth) != 0 {
		t.Fatalf("a saturated seat must not send upstream or rotate: calls=%d auth=%v", calls, auth)
	}
	rows := diskRows(t, statePath)
	if rows["acct-a"].CreditStreak != 0 || rows["acct-a"].CreditCoolUntil != 0 || rows["acct-b"].CreditStreak != 0 {
		t.Fatalf("PoolBusy must not park any credit ladder: %+v %+v", rows["acct-a"], rows["acct-b"])
	}
	if cooling := registry.CoolingSnapshot()["codearts-pool-seatbusy"]; cooling != "" {
		t.Fatalf("PoolBusy must not cool the provider: %v", cooling)
	}
	// Refund the seats: the next turn is served normally, no restart needed.
	// The busy pick advanced the round-robin cursor (legacy _pick moves the
	// seat before _stream_one raises), so this turn lands on sibling B.
	seat.Release()
	seat.Release()
	statusBack, err, framesBack := forwardNative(t, registry, "GLM-5.2", "GLM-5.2")
	if err != nil {
		t.Fatalf("turn after seats were refunded: %v (status %d frames %q)", err, statusBack, framesBack)
	}
	if !strings.Contains(framesBack, "sibling-unused") {
		t.Fatalf("frames = %q, want the next seat in rotation (sibling B)", framesBack)
	}
	calls, auth := upstream.snapshot()
	if calls != 1 || len(auth) != 1 || auth[0] != "AKB" {
		t.Fatalf("after the busy turn only AKB serves: calls=%d auth=%v", calls, auth)
	}
}

// TestCodeArtsRouteSeatBudgetIsPerAccount: account A's seats are spent, but
// sibling B keeps its own budget. A direct turn through B's single-shot view
// serves while A is still saturated; A's own PoolBusy does not touch B's
// table.
func TestCodeArtsRouteSeatBudgetIsPerAccount(t *testing.T) {
	fastCodeartsSeats(t)
	upstream := &codeartsPoolScript{script: map[string][]nativeReply{
		"AKA": {{status: 200, body: codeartsPoolSSE("a-served")}},
		"AKB": {{status: 200, body: codeartsPoolSSE("b-served")}},
	}, used: map[string]int{}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	writeCodeartsState(t, codeartsPoolAccount("acct-a", "AKA"), codeartsPoolAccount("acct-b", "AKB"))
	registry := codeartsPoolRegistry(t, "codearts-pool-seat-per-account", server.URL)
	dispatcher := registry.codeartsDispatcher(&registry.Config[0])
	seatA := dispatcher.Seats.For("acct-a")
	if !seatA.Take() || !seatA.Take() {
		t.Fatal("saturate acct-a")
	}
	// First pick is acct-a (cursor 0) -> PoolBusy presented as 502.
	_, err, _ := forwardNative(t, registry, "GLM-5.2", "GLM-5.2")
	if err == nil || PresentError(err).Code != "pool_busy" {
		t.Fatalf("first turn on saturated acct-a: %v", err)
	}
	// B's table was never touched by A's saturation.
	seatB := dispatcher.Seats.For("acct-b")
	for index := 0; index < codearts.MaxSessions; index++ {
		if !seatB.Take() {
			t.Fatalf("acct-b lost seat %d to acct-a's saturation", index)
		}
	}
	for index := 0; index < codearts.MaxSessions; index++ {
		seatB.Release()
	}
	// While A is still saturated, a turn that picks B (cursor moved to 1 by
	// the busy pick) is served from B's untouched budget.
	_, err, frames := forwardNative(t, registry, "GLM-5.2", "GLM-5.2")
	if err != nil {
		t.Fatalf("turn on sibling B: %v (frames %q)", err, frames)
	}
	if !strings.Contains(frames, "b-served") {
		t.Fatalf("frames = %q, want sibling B served", frames)
	}
	calls, auth := upstream.snapshot()
	if calls != 1 || len(auth) != 1 || auth[0] != "AKB" {
		t.Fatalf("only AKB may serve while acct-a is saturated: calls=%d auth=%v", calls, auth)
	}
	seatA.Release()
	seatA.Release()
}

// TestCodeArtsRouteBundleSenderUsesASharedSeatBudget: the bundle-only
// (no state file) sender owns one per-provider seat table, like legacy
// self._seats. With both seats occupied the next bundle turn answers
// PoolBusy presented as 502, with zero upstream calls; after refunds it
// serves.
func TestCodeArtsRouteBundleSenderUsesASharedSeatBudget(t *testing.T) {
	fastCodeartsSeats(t)
	upstream := &codeartsPoolScript{script: map[string][]nativeReply{}, used: map[string]int{}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	// No TF_CODEARTS_STATE and no state file: bundle sender.
	t.Setenv("TF_CODEARTS_STATE", "")
	t.Setenv("TF_CODEARTS_BUNDLE", `{"access_key":"AKBUNDLE","secret_key":"sk","security_token":"st"}`)
	registry := codeartsPoolRegistry(t, "codearts-bundle-seat", server.URL)
	seats := registry.codeartsBundleSeats("codearts-bundle-seat")
	seat := seats.For("AKBUNDLE")
	if !seat.Take() || !seat.Take() {
		t.Fatal("saturate the bundle credential")
	}
	_, err, frames := forwardNative(t, registry, "GLM-5.2", "GLM-5.2")
	if err == nil || frames != "" {
		t.Fatalf("expected PoolBusy for the saturated bundle credential; frames=%q err=%v", frames, err)
	}
	presented := PresentError(err)
	if presented.Status != 502 || presented.Code != "pool_busy" || presented.Type != "upstream_error" || presented.Message != "CodeArts 账号并发已满（2/2），请稍后重试" {
		t.Fatalf("presented %d/%s/%s %q", presented.Status, presented.Code, presented.Type, presented.Message)
	}
	if calls, _ := upstream.snapshot(); calls != 0 {
		t.Fatalf("saturated bundle must not send upstream: calls=%d", calls)
	}
	// The same registry's table is reused by the next forward (no fresh
	// budget per turn): after refunds the turn serves.
	seat.Release()
	seat.Release()
	_, err, frames = forwardNative(t, registry, "GLM-5.2", "GLM-5.2")
	if err != nil {
		t.Fatalf("bundle turn after refunds: %v (frames %q)", err, frames)
	}
	if calls, _ := upstream.snapshot(); calls != 1 {
		t.Fatalf("upstream calls = %d, want 1", calls)
	}
	// A different provider id keeps its own table.
	other := registry.codeartsBundleSeats("another-provider")
	if other.For("AKBUNDLE") == seat {
		t.Fatal("seat tables must be per provider id")
	}
}
