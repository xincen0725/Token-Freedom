package service

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/grok"
	"github.com/xincen0725/token-freedom/internal/core/providers"
)

// grokPoolScript is a scripted upstream keyed by the account's billing
// identity (x-userid header), so a test walls one login and serves the next.
// Each login consumes its own answer list in order (the last one repeats).
type grokPoolScript struct {
	mu     sync.Mutex
	script map[string][]nativeReply
	used   map[string]int
	auth   []string
	calls  int
}

func (s *grokPoolScript) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.calls++
	s.auth = append(s.auth, r.Header.Get("Authorization"))
	user := r.Header.Get("x-userid")
	answers := s.script[user]
	reply := nativeReply{status: 200, body: grokSSEBody("hi")}
	if len(answers) > 0 {
		index := s.used[user]
		if index >= len(answers) {
			index = len(answers) - 1
		}
		s.used[user] = index + 1
		reply = answers[index]
	}
	s.mu.Unlock()
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(reply.status)
	_, _ = w.Write([]byte(reply.body))
}

func (s *grokPoolScript) bearers() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.auth...)
}

func (s *grokPoolScript) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func newGrokPoolScript(script map[string][]nativeReply) *grokPoolScript {
	return &grokPoolScript{script: script, used: map[string]int{}}
}

// grokWall is the measured rolling-window free-usage wall body.
const grokWall = `{"code":"subscription:free-usage-exhausted","error":"You've used all the included free usage for model grok-4.7 for now. Usage resets over a rolling 24-hour window"}`

// grokPoolRegistry builds a registry with one grok-native provider and the
// routed retry sleeps replaced so tests never wait.
func grokPoolRegistry(t *testing.T, id, base string) *Registry {
	t.Helper()
	registry := NewRegistry([]providers.ProviderConfig{grokProviderConfig(id, base, "grok-4.7")}, nil, t.TempDir())
	registry.RetrySleep = func(float64) {}
	t.Cleanup(ResetNativeRenewalPools)
	return registry
}

// fastGrokPacing makes the per-account RPM gate record its waits instead of
// sleeping them, for the duration of one test.
func fastGrokPacing(t *testing.T) {
	t.Helper()
	previous := GrokPoolWait
	var mu sync.Mutex
	waits := []float64{}
	GrokPoolWait = func(seconds float64) {
		mu.Lock()
		waits = append(waits, seconds)
		mu.Unlock()
	}
	t.Cleanup(func() { GrokPoolWait = previous })
}

// twoLoginRows is a state document with two healthy renewable logins.
func twoLoginRows() map[string]any {
	soon := float64(time.Now().Add(2 * time.Hour).Unix())
	return map[string]any{"accounts": map[string]any{
		"uid-1": map[string]any{"access_token": "at-1", "refresh_token": "rt-1", "user_id": "uid-1", "enabled": true, "expires_at": soon},
		"uid-2": map[string]any{"access_token": "at-2", "refresh_token": "rt-2", "user_id": "uid-2", "enabled": true, "expires_at": soon},
	}}
}

// TestGrokRoutePoolWallsAParksItOnDiskAndServesTheTurnFromTheSibling drives
// the whole gateway path: two file-backed logins, the first seat answers the
// measured 429 free-usage wall. The same turn must be served by the sibling
// (its bearer on the wire), the walled row must be parked in state.json, and
// the sibling must stay clean.
func TestGrokRoutePoolWallsAParksItOnDiskAndServesTheTurnFromTheSibling(t *testing.T) {
	fastGrokPacing(t)
	upstream := newGrokPoolScript(map[string][]nativeReply{
		"uid-1": {{status: 429, body: grokWall}},
		"uid-2": {{status: 200, body: grokSSEBody("from-sibling")}},
	})
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	pointGrokAt(t, server)
	statePath := writeGrokState(t, twoLoginRows())
	t.Setenv("TF_GROK_STATE", statePath)
	t.Setenv("TF_GROK_BUNDLE", "")
	registry := grokPoolRegistry(t, "grok-pool-rotate", server.URL)

	status, err, frames := forwardNative(t, registry, "grok-4.7", "grok-4.7")
	if err != nil {
		t.Fatalf("turn after rotation: %v (status %d frames %q)", err, status, frames)
	}
	if !strings.Contains(frames, "from-sibling") {
		t.Fatalf("frames = %q", frames)
	}
	bearers := upstream.bearers()
	if len(bearers) != 2 || bearers[0] != "Bearer at-1" || bearers[1] != "Bearer at-2" {
		t.Fatalf("bearer sequence = %v, want [Bearer at-1 Bearer at-2]", bearers)
	}
	parked := map[string]grok.Account{}
	for _, row := range grok.NewPool(statePath).Accounts() {
		parked[row.UID] = row
	}
	if parked["uid-1"].QuotaPausedUntil <= float64(time.Now().Unix()) {
		t.Fatalf("uid-1 must be parked on disk: %+v", parked["uid-1"])
	}
	if parked["uid-2"].QuotaPausedUntil != 0 {
		t.Fatalf("uid-2 must stay clean: %+v", parked["uid-2"])
	}
	if parked["uid-1"].AccessToken != "at-1" || parked["uid-2"].AccessToken != "at-2" {
		t.Fatalf("parking must not rewrite credentials: %+v", parked)
	}
	// No TTL configured (provider.QuotaTTLSeconds zero): the guard store keeps
	// the zero in memory only and writes no guards.json.
	if _, statErr := os.Stat(registry.StateDir + "/guards.json"); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("guards.json must not be written without a TTL: %v", statErr)
	}
}

func TestGrokRoutePoolAllWallsSurfaceTheUpstreamQuotaError(t *testing.T) {
	fastGrokPacing(t)
	upstream := newGrokPoolScript(map[string][]nativeReply{
		"uid-1": {{status: 429, body: grokWall}},
		"uid-2": {{status: 429, body: grokWall}},
	})
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	pointGrokAt(t, server)
	statePath := writeGrokState(t, twoLoginRows())
	t.Setenv("TF_GROK_STATE", statePath)
	t.Setenv("TF_GROK_BUNDLE", "")
	registry := grokPoolRegistry(t, "grok-pool-allwall", server.URL)

	status, err, frames := forwardNative(t, registry, "grok-4.7", "grok-4.7")
	if err == nil || frames != "" {
		t.Fatalf("expected a pre-stream wall; status=%d frames=%q err=%v", status, frames, err)
	}
	var refusal *RefusalError
	if errors.As(err, &refusal) {
		t.Fatalf("the last wall is the upstream error object, not a pool refusal: %+v", refusal)
	}
	presented := PresentError(err)
	if presented.Status != 402 || presented.Code != "quota_exhausted" || presented.Type != "quota_error" {
		t.Fatalf("presented %d/%s/%s (%s)", presented.Status, presented.Code, presented.Type, presented.Message)
	}
	if !strings.HasPrefix(presented.Message, `grok HTTP 429: {"code":"subscription:free-usage-exhausted"`) {
		t.Fatalf("message: %q", presented.Message)
	}
	if upstream.count() != 2 {
		t.Fatalf("calls = %d, want 2 (one wall per login, no retry by the route)", upstream.count())
	}
	for _, row := range grok.NewPool(statePath).Accounts() {
		if row.QuotaPausedUntil <= float64(time.Now().Unix()) {
			t.Fatalf("%s not parked: %+v", row.UID, row)
		}
	}
	// One login's budget wall never cools the whole provider (key-level
	// cooling for quota_reset), so the console does not show grok as down.
	if _, cooling := registry.CoolingSnapshot()["grok-pool-allwall"]; cooling {
		t.Fatal("a quota wall must not mark the provider cooling")
	}
}

func TestGrokRoutePoolAllPausedAnswers429QuotaExhaustedWithRetryAfter(t *testing.T) {
	fastGrokPacing(t)
	upstream := newGrokPoolScript(map[string][]nativeReply{})
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	pointGrokAt(t, server)
	soon := float64(time.Now().Add(2 * time.Hour).Unix())
	now := float64(time.Now().Unix())
	statePath := writeGrokState(t, map[string]any{"accounts": map[string]any{
		"uid-1": map[string]any{"access_token": "at-1", "user_id": "uid-1", "enabled": true, "expires_at": soon, "quota_paused_until": now + 600},
		"uid-2": map[string]any{"access_token": "at-2", "user_id": "uid-2", "enabled": true, "expires_at": soon, "quota_paused_until": now + 300},
	}})
	t.Setenv("TF_GROK_STATE", statePath)
	t.Setenv("TF_GROK_BUNDLE", "")
	registry := grokPoolRegistry(t, "grok-pool-paused", server.URL)

	status, err, frames := forwardNative(t, registry, "grok-4.7", "grok-4.7")
	if err == nil || frames != "" {
		t.Fatalf("expected the pool wall; status=%d frames=%q err=%v", status, frames, err)
	}
	var refusal *RefusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("err = %T %v, want *RefusalError", err, err)
	}
	if refusal.Status != 429 || refusal.Code != "quota_exhausted" || refusal.Type != "rate_limit_error" {
		t.Fatalf("refusal: %d %s %s", refusal.Status, refusal.Code, refusal.Type)
	}
	if refusal.RetryAfter == nil || *refusal.RetryAfter < 200 || *refusal.RetryAfter > 301 {
		t.Fatalf("Retry-After = %v, want the earliest reopen (~300 s)", refusal.RetryAfter)
	}
	if *refusal.RetryAfter != float64(int(*refusal.RetryAfter)) {
		t.Fatalf("Retry-After must be whole seconds: %v", *refusal.RetryAfter)
	}
	if !strings.Contains(refusal.Message, "every grok account's free usage is exhausted") || !strings.Contains(refusal.Message, "reopens around") {
		t.Fatalf("message: %q", refusal.Message)
	}
	if upstream.count() != 0 {
		t.Fatalf("a paused pool must not send upstream; calls = %d", upstream.count())
	}
	if _, cooling := registry.CoolingSnapshot()["grok-pool-paused"]; cooling {
		t.Fatal("a spent budget must not mark the provider cooling")
	}
}

func TestGrokRoutePoolWithNothingReadyAnswers503NoCapacity(t *testing.T) {
	fastGrokPacing(t)
	upstream := newGrokPoolScript(map[string][]nativeReply{})
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	pointGrokAt(t, server)
	t.Setenv("TF_GROK_BUNDLE", "")
	for _, tc := range []struct {
		name string
		rows map[string]any
	}{
		{"all disabled", map[string]any{"uid-1": map[string]any{"access_token": "at-1", "enabled": false}}},
		{"tokenless", map[string]any{"uid-1": map[string]any{"enabled": true}}},
		{"empty accounts", map[string]any{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statePath := writeGrokState(t, map[string]any{"accounts": tc.rows})
			t.Setenv("TF_GROK_STATE", statePath)
			registry := grokPoolRegistry(t, "grok-pool-empty", server.URL)
			status, err, frames := forwardNative(t, registry, "grok-4.7", "grok-4.7")
			if err == nil || frames != "" {
				t.Fatalf("expected no_capacity; status=%d frames=%q err=%v", status, frames, err)
			}
			var refusal *RefusalError
			if !errors.As(err, &refusal) {
				t.Fatalf("err = %T %v, want *RefusalError", err, err)
			}
			if refusal.Status != 503 || refusal.Code != "no_capacity" || refusal.Type != "server_error" {
				t.Fatalf("refusal: %d %s %s", refusal.Status, refusal.Code, refusal.Type)
			}
			if refusal.RetryAfter != nil {
				t.Fatalf("no_capacity carries no Retry-After: %v", *refusal.RetryAfter)
			}
			if refusal.Message != "no grok account available" {
				t.Fatalf("message: %q", refusal.Message)
			}
			if upstream.count() != 0 {
				t.Fatalf("calls = %d, want 0", upstream.count())
			}
		})
	}
}

// A parked account stays out of rotation past its 30 min probe stamp when
// the provider carries quota_ttl_seconds: the guard wall persisted in
// <state dir>/guards.json (balance 0 usd) keeps it parked for the rolling
// window, and a fresh Registry (process restart) still skips it.
func TestGrokRoutePoolGuardTTLKeepsAParkedLoginOutPastTheProbe(t *testing.T) {
	fastGrokPacing(t)
	upstream := newGrokPoolScript(map[string][]nativeReply{
		"uid-1": {{status: 429, body: grokWall}},
		"uid-2": {{status: 200, body: grokSSEBody("disk-serving")}},
	})
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	pointGrokAt(t, server)
	statePath := writeGrokState(t, twoLoginRows())
	t.Setenv("TF_GROK_STATE", statePath)
	t.Setenv("TF_GROK_BUNDLE", "")
	stateDir := t.TempDir()
	config := grokProviderConfig("grok-pool-ttl", server.URL, "grok-4.7")
	config.QuotaTTLSeconds = 86400
	registry := NewRegistry([]providers.ProviderConfig{config}, nil, stateDir)
	registry.RetrySleep = func(float64) {}
	t.Cleanup(ResetNativeRenewalPools)

	if _, err, frames := forwardNative(t, registry, "grok-4.7", "grok-4.7"); err != nil || !strings.Contains(frames, "disk-serving") {
		t.Fatalf("first turn: err=%v frames=%q", err, frames)
	}
	raw, readErr := os.ReadFile(stateDir + "/guards.json")
	if readErr != nil {
		t.Fatalf("guards.json not written: %v", readErr)
	}
	for _, needle := range []string{`"grok:intl:uid-1"`, `"remaining": 0`, `"unit": "usd"`, `"at":`} {
		if !strings.Contains(string(raw), needle) {
			t.Fatalf("guards.json missing %q:\n%s", needle, raw)
		}
	}
	if strings.Contains(string(raw), "uid-2") {
		t.Fatalf("the serving sibling must not be recorded:\n%s", raw)
	}
	// Simulate the 30 min probe stamp lapsing on disk: only the guard wall
	// remains.
	pool := grok.NewPool(statePath)
	for _, row := range pool.Accounts() {
		if row.UID == "uid-1" {
			row.QuotaPausedUntil = float64(time.Now().Add(-time.Minute).Unix())
			if err := pool.Upsert(row); err != nil {
				t.Fatal(err)
			}
		}
	}
	ResetNativeRenewalPools()
	restarted := NewRegistry([]providers.ProviderConfig{config}, nil, stateDir)
	restarted.RetrySleep = func(float64) {}
	before := upstream.count()
	for turn := 0; turn < 3; turn++ {
		if _, err, frames := forwardNative(t, restarted, "grok-4.7", "grok-4.7"); err != nil || !strings.Contains(frames, "disk-serving") {
			t.Fatalf("restarted turn %d: err=%v frames=%q", turn, err, frames)
		}
	}
	bearers := upstream.bearers()[before:]
	if len(bearers) != 3 {
		t.Fatalf("restarted calls = %d, want 3", len(bearers))
	}
	for _, bearer := range bearers {
		if bearer != "Bearer at-2" {
			t.Fatalf("walled login served after its probe stamp lapsed: %v", bearers)
		}
	}
}

// Without a TTL the guard zero lives in memory only for the process; the
// persisted 30 min stamp still steers rotation, and a restart with a stale
// file does not crash on an absent guards.json.
func TestGrokRoutePoolWithoutTTLStillRotatesAcrossARestart(t *testing.T) {
	fastGrokPacing(t)
	upstream := newGrokPoolScript(map[string][]nativeReply{
		"uid-1": {{status: 429, body: grokWall}},
		"uid-2": {{status: 200, body: grokSSEBody("restart-ok")}},
	})
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	pointGrokAt(t, server)
	statePath := writeGrokState(t, twoLoginRows())
	t.Setenv("TF_GROK_STATE", statePath)
	t.Setenv("TF_GROK_BUNDLE", "")
	registry := grokPoolRegistry(t, "grok-pool-restart", server.URL)
	if _, err, _ := forwardNative(t, registry, "grok-4.7", "grok-4.7"); err != nil {
		t.Fatalf("first turn: %v", err)
	}
	ResetNativeRenewalPools()
	restarted := grokPoolRegistry(t, "grok-pool-restart", server.URL)
	before := upstream.count()
	if _, err, frames := forwardNative(t, restarted, "grok-4.7", "grok-4.7"); err != nil || !strings.Contains(frames, "restart-ok") {
		t.Fatalf("restarted turn: err=%v frames=%q", err, frames)
	}
	bearers := upstream.bearers()[before:]
	if len(bearers) != 1 || bearers[0] != "Bearer at-2" {
		t.Fatalf("restart must skip the persisted park: %v", bearers)
	}
}
