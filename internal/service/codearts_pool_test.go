package service

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/codearts"
	"github.com/xincen0725/token-freedom/internal/core/providers"
)

// codeartsPoolScript is a scripted codearts chat upstream keyed by the
// AccessKey in the signed Authorization header, so a test can wall one
// account and serve the next. Each account consumes its own answers in order
// (the last repeats).
type codeartsPoolScript struct {
	mu     sync.Mutex
	script map[string][]nativeReply
	used   map[string]int
	auth   []string
	calls  int
}

func (s *codeartsPoolScript) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	accessKey := accessKeyFromAuthorization(r.Header.Get("Authorization"))
	s.mu.Lock()
	s.calls++
	s.auth = append(s.auth, accessKey)
	answers := s.script[accessKey]
	reply := nativeReply{status: 200, body: codeartsPoolSSE("hi")}
	if len(answers) > 0 {
		index := s.used[accessKey]
		if index >= len(answers) {
			index = len(answers) - 1
		}
		s.used[accessKey] = index + 1
		reply = answers[index]
	}
	s.mu.Unlock()
	for key, value := range reply.headers {
		w.Header().Set(key, value)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(reply.status)
	_, _ = w.Write([]byte(reply.body))
}

func accessKeyFromAuthorization(auth string) string {
	const marker = "Access="
	start := strings.Index(auth, marker)
	if start < 0 {
		return ""
	}
	rest := auth[start+len(marker):]
	if comma := strings.Index(rest, ","); comma >= 0 {
		rest = rest[:comma]
	}
	return strings.TrimSpace(rest)
}

func (s *codeartsPoolScript) snapshot() (int, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls, append([]string{}, s.auth...)
}

// codeartsPoolSSE is a complete GLM-5.2 turn: role+content chunk, finish
// stop, [DONE].
func codeartsPoolSSE(text string) string {
	return "data: {\"model\":\"GLM-5.2\",\"choices\":[{\"delta\":{\"content\":\"" + text + "\",\"role\":\"assistant\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"model\":\"GLM-5.2\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"
}

// codeartsCreditWall is the vendor's spent-balance refusal: HTTP 400 with the
// TM.00001050 business code.
const codeartsCreditWall = `{"error_code":"TM.00001050","error_msg":"积分不足"}`

// codeartsPoolAccount is a healthy renewable row (real DPoP key pair so the
// state file keeps its login context).
func codeartsPoolAccount(id, accessKey string) *codearts.Account {
	pair := codearts.GenerateDPoPKeypair(nil)
	return &codearts.Account{
		AccountID: id, AccessKey: accessKey, SecretKey: "SK-" + id, SecurityToken: "ST-" + id,
		RefreshToken: "rt-" + id, PKCEVerifier: "verifier-" + id, HasDpop: true, DPoP: &pair,
		Enabled: true, ExpiresAt: 4102444800,
	}
}

// writeCodeartsState stores the rows in a temp state file and points the
// registry's TF_CODEARTS_STATE at it.
func writeCodeartsState(t *testing.T, rows ...*codearts.Account) string {
	t.Helper()
	statePath := filepath.Join(t.TempDir(), "state.json")
	if err := codearts.SaveState(statePath, rows); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TF_CODEARTS_STATE", statePath)
	t.Setenv("TF_CODEARTS_BUNDLE", "")
	return statePath
}

// codeartsPoolRegistry builds a registry with one codearts-native provider
// and no retry sleeps.
func codeartsPoolRegistry(t *testing.T, id, base string) *Registry {
	t.Helper()
	registry := NewRegistry([]providers.ProviderConfig{codeartsProvider(id, base, "GLM-5.2")}, nil, t.TempDir())
	registry.RetrySleep = func(float64) {}
	t.Cleanup(ResetNativeRenewalPools)
	return registry
}

func diskRows(t *testing.T, path string) map[string]*codearts.Account {
	t.Helper()
	out := map[string]*codearts.Account{}
	for _, row := range codearts.LoadState(path) {
		out[row.AccountID] = row
	}
	return out
}

// TestCodeArtsRoutePoolWallsAParksItOnDiskAndServesTheTurnFromTheSibling
// drives the whole gateway path: account A answers the spent-balance wall,
// the same turn is served by sibling B (its access key on the wire), A is
// parked in state.json at step 1 of the ladder, B stays clean, and the
// provider is not marked cooling.
func TestCodeArtsRoutePoolWallsAParksItOnDiskAndServesTheTurnFromTheSibling(t *testing.T) {
	upstream := &codeartsPoolScript{script: map[string][]nativeReply{
		"AKA": {{status: 400, body: codeartsCreditWall}},
		"AKB": {{status: 200, body: codeartsPoolSSE("from-sibling")}},
	}, used: map[string]int{}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	statePath := writeCodeartsState(t, codeartsPoolAccount("acct-a", "AKA"), codeartsPoolAccount("acct-b", "AKB"))
	registry := codeartsPoolRegistry(t, "codearts-pool-rotate", server.URL)

	before := time.Now().Unix()
	status, err, frames := forwardNative(t, registry, "GLM-5.2", "GLM-5.2")
	if err != nil {
		t.Fatalf("turn after rotation: %v (status %d frames %q)", err, status, frames)
	}
	if !strings.Contains(frames, "from-sibling") {
		t.Fatalf("frames = %q", frames)
	}
	calls, auth := upstream.snapshot()
	if calls != 2 || len(auth) != 2 || auth[0] != "AKA" || auth[1] != "AKB" {
		t.Fatalf("access-key sequence = %v (calls %d), want [AKA AKB]", auth, calls)
	}
	rows := diskRows(t, statePath)
	parked := rows["acct-a"]
	if parked == nil || parked.CreditStreak != 1 || parked.CreditCoolUntil < float64(before)+595 || parked.CreditCoolUntil > float64(time.Now().Unix())+601 {
		t.Fatalf("acct-a must be parked ~now+600 with streak 1: %+v", parked)
	}
	if parked.AccessKey != "AKA" || len(parked.DPoP.PrivateJWK) == 0 {
		t.Fatalf("parking must keep credentials and login context intact: %+v", parked)
	}
	if clean := rows["acct-b"]; clean.CreditStreak != 0 || clean.CreditCoolUntil != 0 {
		t.Fatalf("acct-b must stay clean: %+v", clean)
	}
	if cooling := registry.CoolingSnapshot()["codearts-pool-rotate"]; cooling != "" {
		t.Fatalf("a credit wall must not mark the provider cooling: %v", cooling)
	}
}

// TestCodeArtsRoutePoolAllWallsSurfaceCreditExhaustedAs502: both accounts are
// spent. The adapter raised its 429 credit_exhausted (carrying Retry-After),
// but legacy's route presents unknown codes through api_error_for_event:
// 502 upstream_error, code credit_exhausted, pool message, no Retry-After,
// no RefusalError, no provider cooldown, no route-level retry.
func TestCodeArtsRoutePoolAllWallsSurfaceCreditExhaustedAs502(t *testing.T) {
	upstream := &codeartsPoolScript{script: map[string][]nativeReply{
		"AKA": {{status: 400, body: codeartsCreditWall}},
		"AKB": {{status: 400, body: `{"message":"积分已耗尽，请充值"}`}},
	}, used: map[string]int{}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	statePath := writeCodeartsState(t, codeartsPoolAccount("acct-a", "AKA"), codeartsPoolAccount("acct-b", "AKB"))
	registry := codeartsPoolRegistry(t, "codearts-pool-allwall", server.URL)

	status, err, frames := forwardNative(t, registry, "GLM-5.2", "GLM-5.2")
	if err == nil || frames != "" {
		t.Fatalf("expected a pre-stream wall; status=%d frames=%q err=%v", status, frames, err)
	}
	var refusal *RefusalError
	if errors.As(err, &refusal) {
		t.Fatalf("codearts walls are not RefusalError: %+v", refusal)
	}
	var typed *codearts.UpstreamError
	if !errors.As(err, &typed) {
		t.Fatalf("err = %T %v, want *codearts.UpstreamError", err, err)
	}
	if typed.Status != 429 || typed.Code != "credit_exhausted" || typed.Type != "rate_limit_error" {
		t.Fatalf("adapter-layer error: %+v", typed)
	}
	if typed.Message != codearts.PoolCreditExhaustedMessage {
		t.Fatalf("adapter-layer message: %q", typed.Message)
	}
	if typed.Headers["Retry-After"] == "" {
		t.Fatalf("adapter-layer error must carry Retry-After: %v", typed.Headers)
	}
	presented := PresentError(err)
	if presented.Status != 502 || presented.Code != "credit_exhausted" || presented.Type != "upstream_error" {
		t.Fatalf("presented %d/%s/%s (%s)", presented.Status, presented.Code, presented.Type, presented.Message)
	}
	if presented.Message != "CodeArts 积分已耗尽：本轮探测的账号都在积分冷却中，请等待恢复或补充积分" {
		t.Fatalf("pool message: %q", presented.Message)
	}
	calls, _ := upstream.snapshot()
	if calls != 2 {
		t.Fatalf("upstream calls = %d, want 2 (one wall per account, no retry by the route)", calls)
	}
	rows := diskRows(t, statePath)
	for _, id := range []string{"acct-a", "acct-b"} {
		if rows[id].CreditStreak != 1 || rows[id].CreditCoolUntil <= float64(time.Now().Unix()) {
			t.Fatalf("%s not parked: %+v", id, rows[id])
		}
	}
	if cooling := registry.CoolingSnapshot()["codearts-pool-allwall"]; cooling != "" {
		t.Fatalf("a credit wall must not mark the provider cooling: %v", cooling)
	}
}

// TestCodeArtsRoutePoolAllParkedAnswers502NoCapacityWithoutUpstream: once
// every account is already parked, the next turn's first pick raises the
// original NoCapacity; it is presented as 502 no_capacity upstream_error and
// nothing is sent upstream.
func TestCodeArtsRoutePoolAllParkedAnswers502NoCapacityWithoutUpstream(t *testing.T) {
	upstream := &codeartsPoolScript{script: map[string][]nativeReply{}, used: map[string]int{}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	now := time.Now().Unix()
	a := codeartsPoolAccount("acct-a", "AKA")
	a.CreditStreak = 3
	a.CreditCoolUntil = float64(now) + 900
	b := codeartsPoolAccount("acct-b", "AKB")
	b.CreditStreak = 1
	b.CreditCoolUntil = float64(now) + 300
	writeCodeartsState(t, a, b)
	registry := codeartsPoolRegistry(t, "codearts-pool-parked", server.URL)

	status, err, frames := forwardNative(t, registry, "GLM-5.2", "GLM-5.2")
	if err == nil || frames != "" {
		t.Fatalf("expected no_capacity; status=%d frames=%q err=%v", status, frames, err)
	}
	var refusal *RefusalError
	if errors.As(err, &refusal) {
		t.Fatalf("NoCapacity is not a RefusalError: %+v", refusal)
	}
	var typed *codearts.UpstreamError
	if !errors.As(err, &typed) {
		t.Fatalf("err = %T %v, want *codearts.UpstreamError", err, err)
	}
	if typed.Status != 503 || typed.Code != "no_capacity" || typed.Type != "server_error" {
		t.Fatalf("adapter-layer error: %+v", typed)
	}
	presented := PresentError(err)
	if presented.Status != 502 || presented.Code != "no_capacity" || presented.Type != "upstream_error" {
		t.Fatalf("presented %d/%s/%s", presented.Status, presented.Code, presented.Type)
	}
	if presented.Message != codearts.NoCapacityMessage {
		t.Fatalf("message: %q", presented.Message)
	}
	if calls, _ := upstream.snapshot(); calls != 0 {
		t.Fatalf("a parked pool must not send upstream; calls = %d", calls)
	}
	if cooling := registry.CoolingSnapshot()["codearts-pool-parked"]; cooling != "" {
		t.Fatalf("no_capacity must not mark the provider cooling: %v", cooling)
	}
}

// TestCodeArtsRouteSingleAccountWallAnswers502CreditExhausted: one account,
// one wall -> the pool text (not the raw account message), parked, presented
// as 502 credit_exhausted.
func TestCodeArtsRouteSingleAccountWallAnswers502CreditExhausted(t *testing.T) {
	upstream := &codeartsPoolScript{script: map[string][]nativeReply{
		"AKA": {{status: 400, body: codeartsCreditWall}},
	}, used: map[string]int{}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	statePath := writeCodeartsState(t, codeartsPoolAccount("acct-a", "AKA"))
	registry := codeartsPoolRegistry(t, "codearts-pool-single", server.URL)

	_, err, frames := forwardNative(t, registry, "GLM-5.2", "GLM-5.2")
	if err == nil || frames != "" {
		t.Fatalf("expected the credit wall; frames=%q err=%v", frames, err)
	}
	presented := PresentError(err)
	if presented.Status != 502 || presented.Code != "credit_exhausted" || presented.Type != "upstream_error" || presented.Message != codearts.PoolCreditExhaustedMessage {
		t.Fatalf("presented %d/%s/%s %q", presented.Status, presented.Code, presented.Type, presented.Message)
	}
	if calls, _ := upstream.snapshot(); calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	if row := diskRows(t, statePath)["acct-a"]; row.CreditStreak != 1 || row.CreditCoolUntil <= float64(time.Now().Unix()) {
		t.Fatalf("not parked: %+v", row)
	}
}

// TestCodeArtsRouteReopenedParkIsServedThenClearedOnDisk: a row whose park
// lapsed is picked again; a served turn zeroes streak and cool in state.json.
func TestCodeArtsRouteReopenedParkIsServedThenClearedOnDisk(t *testing.T) {
	upstream := &codeartsPoolScript{script: map[string][]nativeReply{
		"AKA": {{status: 200, body: codeartsPoolSSE("back-online")}},
	}, used: map[string]int{}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	a := codeartsPoolAccount("acct-a", "AKA")
	a.CreditStreak = 2
	a.CreditCoolUntil = float64(time.Now().Unix()) - 5
	statePath := writeCodeartsState(t, a)
	registry := codeartsPoolRegistry(t, "codearts-pool-reopen", server.URL)

	status, err, frames := forwardNative(t, registry, "GLM-5.2", "GLM-5.2")
	if err != nil {
		t.Fatalf("turn after reopen: %v (status %d frames %q)", err, status, frames)
	}
	if !strings.Contains(frames, "back-online") {
		t.Fatalf("frames = %q", frames)
	}
	row := diskRows(t, statePath)["acct-a"]
	if row.CreditStreak != 0 || row.CreditCoolUntil != 0 {
		t.Fatalf("served turn must clear the ladder on disk: %+v", row)
	}
}

// TestCodeArtsRoutePlainFailuresStillSurfaceTheirOwnEnvelope: a non-credit
// 400 or 429 is not rotated, not parked, and keeps the existing presentation
// (400 invalid_request for the plain 400; 429 rate_limited for the 429).
func TestCodeArtsRoutePlainFailuresStillSurfaceTheirOwnEnvelope(t *testing.T) {
	for _, tc := range []struct {
		name       string
		reply      nativeReply
		wantStatus int
		wantCode   string
		wantType   string
	}{
		{"plain 400", nativeReply{status: 400, body: `{"error_code":"XX.999","error_msg":"weird"}`}, 400, "invalid_request", "invalid_request_error"},
		{"plain 429", nativeReply{status: 429, body: `{"error_code":"X.429","error_msg":"slow"}`}, 429, "rate_limited", "rate_limit_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &codeartsPoolScript{script: map[string][]nativeReply{
				"AKA": {tc.reply},
				"AKB": {{status: 200, body: codeartsPoolSSE("unused")}},
			}, used: map[string]int{}}
			server := httptest.NewServer(upstream)
			t.Cleanup(server.Close)
			statePath := writeCodeartsState(t, codeartsPoolAccount("acct-a", "AKA"), codeartsPoolAccount("acct-b", "AKB"))
			registry := codeartsPoolRegistry(t, "codearts-pool-plain", server.URL)

			_, err, frames := forwardNative(t, registry, "GLM-5.2", "GLM-5.2")
			if err == nil || frames != "" {
				t.Fatalf("expected a pre-stream failure; frames=%q err=%v", frames, err)
			}
			presented := PresentError(err)
			if presented.Status != tc.wantStatus || presented.Code != tc.wantCode || presented.Type != tc.wantType {
				t.Fatalf("presented %d/%s/%s, want %d/%s/%s", presented.Status, presented.Code, presented.Type, tc.wantStatus, tc.wantCode, tc.wantType)
			}
			calls, auth := upstream.snapshot()
			if calls != 1 || auth[0] != "AKA" {
				t.Fatalf("non-credit failure must not rotate: calls=%d auth=%v", calls, auth)
			}
			if rows := diskRows(t, statePath); rows["acct-a"].CreditStreak != 0 || rows["acct-b"].CreditStreak != 0 {
				t.Fatalf("non-credit failure must not park: %+v %+v", rows["acct-a"], rows["acct-b"])
			}
		})
	}
}

// TestCodeArtsRouteStateFileWithNoUsableRowAnswers502NoCapacity: a state
// file exists but holds no enabled renewable account. Unlike the bundle-only
// path, the route must not silently fall back to the bundle: it answers
// no_capacity and sends nothing.
func TestCodeArtsRouteStateFileWithNoUsableRowAnswers502NoCapacity(t *testing.T) {
	upstream := &codeartsPoolScript{script: map[string][]nativeReply{}, used: map[string]int{}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	disabled := codeartsPoolAccount("acct-off", "AKOFF")
	disabled.Enabled = false
	writeCodeartsState(t, disabled)
	registry := codeartsPoolRegistry(t, "codearts-pool-empty", server.URL)

	_, err, frames := forwardNative(t, registry, "GLM-5.2", "GLM-5.2")
	if err == nil || frames != "" {
		t.Fatalf("expected no_capacity; frames=%q err=%v", frames, err)
	}
	presented := PresentError(err)
	if presented.Status != 502 || presented.Code != "no_capacity" || presented.Type != "upstream_error" {
		t.Fatalf("presented %d/%s/%s (%s)", presented.Status, presented.Code, presented.Type, presented.Message)
	}
	if calls, _ := upstream.snapshot(); calls != 0 {
		t.Fatalf("calls = %d, want 0", calls)
	}
}

// TestCodeArtsRouteGuardsQuotaBlockedAccountIsSkipped: the shared guard store
// recorded a zero balance for account A (platform codearts, realm intl); the
// picker skips it even though its own row is not parked.
func TestCodeArtsRouteGuardsQuotaBlockedAccountIsSkipped(t *testing.T) {
	upstream := &codeartsPoolScript{script: map[string][]nativeReply{
		"AKA": {{status: 200, body: codeartsPoolSSE("guarded-out")}},
		"AKB": {{status: 200, body: codeartsPoolSSE("served-by-b")}},
	}, used: map[string]int{}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	writeCodeartsState(t, codeartsPoolAccount("acct-a", "AKA"), codeartsPoolAccount("acct-b", "AKB"))
	registry := codeartsPoolRegistry(t, "codearts-pool-guard", server.URL)
	if dispatcher := registry.codeartsDispatcher(&registry.Config[0]); dispatcher == nil {
		t.Fatal("dispatcher must exist for a state-file provider")
	}
	zero := 0.0
	registry.renewalPools().codeart["codearts-pool-guard"].quota.SetQuota("codearts", "intl", "acct-a", &zero, "usd", nil)

	status, err, frames := forwardNative(t, registry, "GLM-5.2", "GLM-5.2")
	if err != nil {
		t.Fatalf("turn: %v (status %d frames %q)", err, status, frames)
	}
	if !strings.Contains(frames, "served-by-b") {
		t.Fatalf("frames = %q", frames)
	}
	if calls, auth := upstream.snapshot(); calls != 1 || len(auth) != 1 || auth[0] != "AKB" {
		t.Fatalf("guarded account must not be picked: calls=%d auth=%v", calls, auth)
	}
}
