package httpd

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/codearts"
	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/service"
)

// codeartsPoolWall is the vendor's spent-balance refusal: HTTP 400 with the
// TM.00001050 business code.
const codeartsPoolWall = `{"error_code":"TM.00001050","error_msg":"积分不足"}`

// codeartsHTTPUpstream answers by the AccessKey in the signed Authorization
// header, each account consuming its own scripted replies in order.
type codeartsHTTPUpstream struct {
	mu     sync.Mutex
	script map[string][]upstreamReply
	used   map[string]int
	calls  int
	keys   []string
}

func (c *codeartsHTTPUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	key := ""
	if start := strings.Index(auth, "Access="); start >= 0 {
		rest := auth[start+len("Access="):]
		if comma := strings.Index(rest, ","); comma >= 0 {
			rest = rest[:comma]
		}
		key = strings.TrimSpace(rest)
	}
	c.mu.Lock()
	c.calls++
	c.keys = append(c.keys, key)
	answers := c.script[key]
	reply := upstreamReply{status: 200, body: codeartsPoolSSE("hi")}
	if len(answers) > 0 {
		index := c.used[key]
		if index >= len(answers) {
			index = len(answers) - 1
		}
		c.used[key] = index + 1
		reply = answers[index]
	}
	c.mu.Unlock()
	for name, value := range reply.headers {
		w.Header().Set(name, value)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(reply.status)
	_, _ = w.Write([]byte(reply.body))
}

func (c *codeartsHTTPUpstream) snapshot() (int, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls, append([]string{}, c.keys...)
}

// codeartsPoolSSE is a complete GLM-5.2 turn.
func codeartsPoolSSE(text string) string {
	return "data: {\"model\":\"GLM-5.2\",\"choices\":[{\"delta\":{\"content\":\"" + text + "\",\"role\":\"assistant\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"model\":\"GLM-5.2\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"
}

func codeartsHTTPAccount(id, accessKey string) *codearts.Account {
	pair := codearts.GenerateDPoPKeypair(nil)
	return &codearts.Account{
		AccountID: id, AccessKey: accessKey, SecretKey: "SK-" + id, SecurityToken: "ST-" + id,
		RefreshToken: "rt-" + id, PKCEVerifier: "verifier-" + id, HasDpop: true, DPoP: &pair,
		Enabled: true, ExpiresAt: 4102444800,
	}
}

// codeartsPoolServer builds a real httpd Server whose only provider is a
// codearts-native pool over file-backed accounts pointing at a local
// scripted upstream.
func codeartsPoolServer(t *testing.T, accounts []*codearts.Account, script map[string][]upstreamReply) (*Server, *codeartsHTTPUpstream, string) {
	t.Helper()
	upstream := &codeartsHTTPUpstream{script: script, used: map[string]int{}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	stateDir := t.TempDir()
	stateFile := filepath.Join(t.TempDir(), "codearts", "state.json")
	if err := os.MkdirAll(filepath.Dir(stateFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := codearts.SaveState(stateFile, accounts); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TF_CODEARTS_STATE", stateFile)
	t.Setenv("TF_CODEARTS_BUNDLE", "")
	config := providers.ProviderConfig{
		ID: "codearts-http", Platform: "codearts", Realm: "intl", Kind: "codearts-native",
		BaseURL: server.URL, Models: []string{"GLM-5.2"}, Enabled: true,
		MaxRPM: 30, TimeoutSeconds: 5, HealthPath: "/health",
	}
	config.Normalise()
	registry := service.NewRegistry([]providers.ProviderConfig{config}, nil, stateDir)
	registry.RetrySleep = func(float64) {}
	t.Cleanup(service.ResetNativeRenewalPools)
	srv := &Server{
		Config: Config{
			ModelsDir:     filepath.Join(t.TempDir(), "catalog"),
			ProvidersFile: "unused.toml",
			Backend:       "go",
		},
		Registry: registry,
	}
	return srv, upstream, stateFile
}

func postCodeArtsChat(t *testing.T, srv *Server) *httptest.ResponseRecorder {
	t.Helper()
	return postChat(t, srv, []byte(`{"model":"GLM-5.2","messages":[{"role":"user","content":"hi"}],"stream":true}`))
}

func codeartsRows(t *testing.T, stateFile string) map[string]*codearts.Account {
	t.Helper()
	out := map[string]*codearts.Account{}
	for _, row := range codearts.LoadState(stateFile) {
		out[row.AccountID] = row
	}
	return out
}

// TestCodeArtsHTTPPoolWallRotatesInsideTheTurnAndAnswersSSE drives the real
// HTTP handler: the first account answers the credit wall, the same request
// is served by the sibling as a normal 200 SSE stream, and the walled row is
// parked in the state file.
func TestCodeArtsHTTPPoolWallRotatesInsideTheTurnAndAnswersSSE(t *testing.T) {
	srv, upstream, stateFile := codeartsPoolServer(t,
		[]*codearts.Account{codeartsHTTPAccount("acct-a", "AKA"), codeartsHTTPAccount("acct-b", "AKB")},
		map[string][]upstreamReply{
			"AKA": {{status: 400, body: codeartsPoolWall}},
			"AKB": {{status: 200, body: codeartsPoolSSE("served-by-sibling")}},
		})
	before := time.Now().Unix()
	rec := postCodeArtsChat(t, srv)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content-type = %q", ct)
	}
	if !strings.Contains(rec.Body.String(), "served-by-sibling") {
		t.Fatalf("body = %s", rec.Body.String())
	}
	calls, keys := upstream.snapshot()
	if calls != 2 || len(keys) != 2 || keys[0] != "AKA" || keys[1] != "AKB" {
		t.Fatalf("upstream calls=%d access keys=%v", calls, keys)
	}
	rows := codeartsRows(t, stateFile)
	parked := rows["acct-a"]
	if parked == nil || parked.CreditStreak != 1 || parked.CreditCoolUntil < float64(before)+595 || parked.CreditCoolUntil > float64(time.Now().Unix())+601 {
		t.Fatalf("acct-a must be parked on disk ~now+600 with streak 1: %+v", parked)
	}
	if clean := rows["acct-b"]; clean.CreditStreak != 0 || clean.CreditCoolUntil != 0 {
		t.Fatalf("acct-b must stay clean: %+v", clean)
	}
}

// TestCodeArtsHTTPAllWallsAnswer502CreditExhaustedWithoutRetryAfter: the
// real wire envelope for a spent pool. Legacy presents unknown native codes
// through api_error_for_event: HTTP 502 JSON upstream_error with the code
// preserved, the pool message, and no Retry-After header — not a 429 SSE
// frame and not a JSON error carrying the adapter's 429.
func TestCodeArtsHTTPAllWallsAnswer502CreditExhaustedWithoutRetryAfter(t *testing.T) {
	srv, upstream, stateFile := codeartsPoolServer(t,
		[]*codearts.Account{codeartsHTTPAccount("acct-a", "AKA"), codeartsHTTPAccount("acct-b", "AKB")},
		map[string][]upstreamReply{
			"AKA": {{status: 400, body: codeartsPoolWall}},
			"AKB": {{status: 400, body: `{"message":"CREDIT_EXHAUSTED"}`}},
		})
	rec := postCodeArtsChat(t, srv)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502 (body %s)", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content-type = %q, want JSON error", ct)
	}
	if got := rec.Header().Get("Retry-After"); got != "" {
		t.Fatalf("Retry-After must not leak on the presented envelope: %q", got)
	}
	if strings.Contains(rec.Body.String(), "data:") {
		t.Fatalf("no SSE frames for a pre-stream wall: %s", rec.Body.String())
	}
	envelope, _ := decodeErrorEnvelope(t, rec)["error"].(map[string]any)
	wantMessage := "CodeArts 积分已耗尽：本轮探测的账号都在积分冷却中，请等待恢复或补充积分"
	if envelope == nil || envelope["code"] != "credit_exhausted" || envelope["type"] != "upstream_error" || envelope["message"] != wantMessage {
		t.Fatalf("envelope = %#v", envelope)
	}
	if calls, _ := upstream.snapshot(); calls != 2 {
		t.Fatalf("upstream calls = %d, want 2 (one probe per account)", calls)
	}
	rows := codeartsRows(t, stateFile)
	for _, id := range []string{"acct-a", "acct-b"} {
		if rows[id].CreditStreak != 1 || rows[id].CreditCoolUntil <= float64(time.Now().Unix()) {
			t.Fatalf("%s not parked: %+v", id, rows[id])
		}
	}
	// A second request finds every account already parked: 502 no_capacity,
	// same presentation, and nothing is sent upstream.
	rec2 := postCodeArtsChat(t, srv)
	if rec2.Code != http.StatusBadGateway {
		t.Fatalf("second status = %d, want 502 (body %s)", rec2.Code, rec2.Body.String())
	}
	envelope2, _ := decodeErrorEnvelope(t, rec2)["error"].(map[string]any)
	if envelope2 == nil || envelope2["code"] != "no_capacity" || envelope2["type"] != "upstream_error" {
		t.Fatalf("second envelope = %#v", envelope2)
	}
	if msg, _ := envelope2["message"].(string); !strings.HasPrefix(msg, "没有可用的 CodeArts 账号：") {
		t.Fatalf("second message = %q", msg)
	}
	if got := rec2.Header().Get("Retry-After"); got != "" {
		t.Fatalf("no_capacity must not carry Retry-After: %q", got)
	}
	if calls, _ := upstream.snapshot(); calls != 2 {
		t.Fatalf("already-parked pool must not call upstream again: calls = %d", calls)
	}
}

// TestCodeArtsHTTPSingleSpentAccountAnswers502CreditExhausted: one file-backed
// account hitting the wall -> 502 credit_exhausted with the pool message.
func TestCodeArtsHTTPSingleSpentAccountAnswers502CreditExhausted(t *testing.T) {
	srv, upstream, stateFile := codeartsPoolServer(t,
		[]*codearts.Account{codeartsHTTPAccount("acct-a", "AKA")},
		map[string][]upstreamReply{"AKA": {{status: 400, body: codeartsPoolWall}}})
	rec := postCodeArtsChat(t, srv)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502 (body %s)", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Retry-After"); got != "" {
		t.Fatalf("Retry-After leaked: %q", got)
	}
	envelope, _ := decodeErrorEnvelope(t, rec)["error"].(map[string]any)
	if envelope == nil || envelope["code"] != "credit_exhausted" || envelope["type"] != "upstream_error" ||
		envelope["message"] != "CodeArts 积分已耗尽：本轮探测的账号都在积分冷却中，请等待恢复或补充积分" {
		t.Fatalf("envelope = %#v", envelope)
	}
	if calls, _ := upstream.snapshot(); calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	if row := codeartsRows(t, stateFile)["acct-a"]; row.CreditStreak != 1 || row.CreditCoolUntil <= float64(time.Now().Unix()) {
		t.Fatalf("not parked: %+v", row)
	}
}

// TestCodeArtsHTTPStateFileWithNoUsableRowAnswers502NoCapacity: the state file
// exists but contains only a disabled account. The route answers the pool
// refusal (not the bundle) and never contacts upstream.
func TestCodeArtsHTTPStateFileWithNoUsableRowAnswers502NoCapacity(t *testing.T) {
	disabled := codeartsHTTPAccount("acct-off", "AKOFF")
	disabled.Enabled = false
	srv, upstream, _ := codeartsPoolServer(t, []*codearts.Account{disabled}, map[string][]upstreamReply{})
	rec := postCodeArtsChat(t, srv)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502 (body %s)", rec.Code, rec.Body.String())
	}
	envelope, _ := decodeErrorEnvelope(t, rec)["error"].(map[string]any)
	if envelope == nil || envelope["code"] != "no_capacity" || envelope["type"] != "upstream_error" {
		t.Fatalf("envelope = %#v", envelope)
	}
	if calls, _ := upstream.snapshot(); calls != 0 {
		t.Fatalf("calls = %d, want 0", calls)
	}
}

// TestCodeArtsHTTPInBandCreditFrameStays200SSEWithRawCode: an HTTP 200 stream
// whose only payload is the credit error frame is yielded as a retryable
// error event with the raw upstream code/message; since nothing real was
// produced the first ERROR frame is re-presented as a real HTTP error
// (api_error_for_event: unknown raw code TM.00001050 -> 502 upstream_error),
// no account is parked, and no sibling is tried.
func TestCodeArtsHTTPInBandCreditFrameStays200SSEWithRawCode(t *testing.T) {
	srv, upstream, stateFile := codeartsPoolServer(t,
		[]*codearts.Account{codeartsHTTPAccount("acct-a", "AKA"), codeartsHTTPAccount("acct-b", "AKB")},
		map[string][]upstreamReply{
			"AKA": {{status: 200, body: "data: {\"error_code\":\"TM.00001050\",\"error_msg\":\"credits exhausted\"}\n\ndata: [DONE]\n\n"}},
		})
	rec := postCodeArtsChat(t, srv)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502 upstream_error for the raw code (body %s)", rec.Code, rec.Body.String())
	}
	envelope, _ := decodeErrorEnvelope(t, rec)["error"].(map[string]any)
	if envelope == nil || envelope["code"] != "TM.00001050" || envelope["type"] != "upstream_error" || envelope["message"] != "credits exhausted" {
		t.Fatalf("envelope = %#v", envelope)
	}
	if calls, keys := upstream.snapshot(); calls != 1 || len(keys) != 1 || keys[0] != "AKA" {
		t.Fatalf("in-band frame must not rotate: calls=%d keys=%v", calls, keys)
	}
	if rows := codeartsRows(t, stateFile); rows["acct-a"].CreditStreak != 0 || rows["acct-a"].CreditCoolUntil != 0 || rows["acct-b"].CreditStreak != 0 {
		t.Fatalf("in-band frame must not park: %+v %+v", rows["acct-a"], rows["acct-b"])
	}
}

// TestCodeArtsHTTPInBandCreditFrameAfterTextIsA200InBandError: the docs in
// stream_sink.go say a raw mid-stream ERROR frame goes in-band when it is
// yielded as a frame rather than raised. Verify the wire outcome for a stream
// that delivers text and then the error frame, so the contract is pinned by a
// test rather than assumed.
func TestCodeArtsHTTPInBandCreditFrameAfterTextIsA200InBandError(t *testing.T) {
	body := "data: {\"model\":\"GLM-5.2\",\"choices\":[{\"delta\":{\"content\":\"partial\",\"role\":\"assistant\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"error_code\":\"TM.00001050\",\"error_msg\":\"credits exhausted\"}\n\ndata: [DONE]\n\n"
	srv, upstream, stateFile := codeartsPoolServer(t,
		[]*codearts.Account{codeartsHTTPAccount("acct-a", "AKA"), codeartsHTTPAccount("acct-b", "AKB")},
		map[string][]upstreamReply{"AKA": {{status: 200, body: body}}})
	rec := postCodeArtsChat(t, srv)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "partial") || !strings.Contains(rec.Body.String(), "TM.00001050") {
		t.Fatalf("body = %s", rec.Body.String())
	}
	if calls, _ := upstream.snapshot(); calls != 1 {
		t.Fatalf("calls = %d, want 1 (no rotation after output)", calls)
	}
	if rows := codeartsRows(t, stateFile); rows["acct-a"].CreditStreak != 0 || rows["acct-b"].CreditStreak != 0 {
		t.Fatalf("in-band frame must not park: %+v %+v", rows["acct-a"], rows["acct-b"])
	}
}

// TestCodeArtsHTTPPlainFailureKeepsItsOwnEnvelope: a non-credit 400 with an
// unknown code still reaches the client as 400 invalid_request_error, and a
// plain 429 as 429 rate_limit_error (the existing classifier contract).
func TestCodeArtsHTTPPlainFailureKeepsItsOwnEnvelope(t *testing.T) {
	srv, upstream, stateFile := codeartsPoolServer(t,
		[]*codearts.Account{codeartsHTTPAccount("acct-a", "AKA"), codeartsHTTPAccount("acct-b", "AKB")},
		map[string][]upstreamReply{
			"AKA": {{status: 400, body: `{"error_code":"XX.999","error_msg":"weird"}`}},
		})
	rec := postCodeArtsChat(t, srv)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body %s)", rec.Code, rec.Body.String())
	}
	envelope, _ := decodeErrorEnvelope(t, rec)["error"].(map[string]any)
	if envelope == nil || envelope["code"] != "invalid_request" || envelope["type"] != "invalid_request_error" {
		t.Fatalf("envelope = %#v", envelope)
	}
	if calls, _ := upstream.snapshot(); calls != 1 {
		t.Fatalf("plain 400 must not rotate: calls = %d", calls)
	}
	if rows := codeartsRows(t, stateFile); rows["acct-a"].CreditStreak != 0 || rows["acct-b"].CreditStreak != 0 {
		t.Fatalf("plain 400 must not park: %+v %+v", rows["acct-a"], rows["acct-b"])
	}
}
