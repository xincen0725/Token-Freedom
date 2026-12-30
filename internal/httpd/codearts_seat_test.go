package httpd

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/codearts"
	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/service"
)

// shrinkCodeartsSeatWait makes the codearts seat wait tiny for one test.
func shrinkCodeartsSeatWait(t *testing.T) {
	t.Helper()
	previous := service.CodeartsSeatWait
	service.CodeartsSeatWait = 40 * time.Millisecond
	t.Cleanup(func() { service.CodeartsSeatWait = previous })
}

// blockingCodeartsUpstream holds every chat call until release is closed, so
// a test can keep exactly MaxSessions turns in flight and watch the next one
// run out of seats. arrived signals each call that reached the upstream.
type blockingCodeartsUpstream struct {
	mu      sync.Mutex
	calls   int
	keys    []string
	arrived chan string
	release chan struct{}
}

func newBlockingCodeartsUpstream() *blockingCodeartsUpstream {
	return &blockingCodeartsUpstream{arrived: make(chan string, 8), release: make(chan struct{})}
}

func (b *blockingCodeartsUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	key := ""
	if start := strings.Index(auth, "Access="); start >= 0 {
		rest := auth[start+len("Access="):]
		if comma := strings.Index(rest, ","); comma >= 0 {
			rest = rest[:comma]
		}
		key = strings.TrimSpace(rest)
	}
	b.mu.Lock()
	b.calls++
	b.keys = append(b.keys, key)
	b.mu.Unlock()
	select {
	case b.arrived <- key:
	default:
	}
	<-b.release
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(200)
	_, _ = w.Write([]byte(codeartsPoolSSE("served-" + key)))
}

func (b *blockingCodeartsUpstream) snapshot() (int, []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls, append([]string{}, b.keys...)
}

func codeartsServerWithUpstream(t *testing.T, stateDir, stateFile string, accounts []*codearts.Account, upstreamURL string, withState bool) *Server {
	t.Helper()
	if withState {
		if err := codearts.SaveState(stateFile, accounts); err != nil {
			t.Fatal(err)
		}
		t.Setenv("TF_CODEARTS_STATE", stateFile)
		t.Setenv("TF_CODEARTS_BUNDLE", "")
	} else {
		t.Setenv("TF_CODEARTS_STATE", "")
		t.Setenv("TF_CODEARTS_BUNDLE", `{"access_key":"AKBUNDLE","secret_key":"sk","security_token":"st"}`)
	}
	config := providers.ProviderConfig{
		ID: "codearts-http", Platform: "codearts", Realm: "intl", Kind: "codearts-native",
		BaseURL: upstreamURL, Models: []string{"GLM-5.2"}, Enabled: true,
		MaxRPM: 30, TimeoutSeconds: 5, HealthPath: "/health",
	}
	config.Normalise()
	registry := service.NewRegistry([]providers.ProviderConfig{config}, nil, stateDir)
	registry.RetrySleep = func(float64) {}
	t.Cleanup(service.ResetNativeRenewalPools)
	return &Server{
		Config: Config{
			ModelsDir:     t.TempDir(),
			ProvidersFile: "unused.toml",
			Backend:       "go",
		},
		Registry: registry,
	}
}

// TestCodeArtsHTTPSaturatedSeatAnswers502PoolBusyWithoutUpstream drives the
// real handler: two turns for the only account are in flight (both seats of
// legacy MAX_SESSIONS=2 held inside the upstream). A third request waits the
// seat wait, gives up with the legacy PoolBusy, and the client sees HTTP 502
// JSON pool_busy / upstream_error carrying 并发已满（2/2），请稍后重试 with
// no Retry-After header. The third request never reaches upstream, and once
// the two in-flight turns finish the next request is served.
func TestCodeArtsHTTPSaturatedSeatAnswers502PoolBusyWithoutUpstream(t *testing.T) {
	shrinkCodeartsSeatWait(t)
	upstream := newBlockingCodeartsUpstream()
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	stateDir := t.TempDir()
	stateFile := t.TempDir() + "/codearts/state.json"
	srv := codeartsServerWithUpstream(t, stateDir, stateFile, []*codearts.Account{codeartsHTTPAccount("acct-a", "AKA")}, server.URL, true)

	var wg sync.WaitGroup
	recorders := make([]*httptest.ResponseRecorder, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			recorders[index] = postCodeArtsChat(t, srv)
		}(i)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-upstream.arrived:
		case <-time.After(3 * time.Second):
			t.Fatal("two turns did not reach the upstream")
		}
	}
	// Third request while both seats are held.
	busy := postCodeArtsChat(t, srv)
	if busy.Code != http.StatusBadGateway {
		t.Fatalf("busy status = %d, want 502 (body %s)", busy.Code, busy.Body.String())
	}
	if ct := busy.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("busy content-type = %q", ct)
	}
	if got := busy.Header().Get("Retry-After"); got != "" {
		t.Fatalf("the route presenter forwards no Retry-After: %q", got)
	}
	if strings.Contains(busy.Body.String(), "data:") {
		t.Fatalf("no SSE frames for the refused turn: %s", busy.Body.String())
	}
	envelope, _ := decodeErrorEnvelope(t, busy)["error"].(map[string]any)
	if envelope == nil || envelope["code"] != "pool_busy" || envelope["type"] != "upstream_error" ||
		envelope["message"] != "CodeArts 账号并发已满（2/2），请稍后重试" {
		t.Fatalf("envelope = %#v", envelope)
	}
	if calls, _ := upstream.snapshot(); calls != 2 {
		t.Fatalf("the busy turn must not reach upstream: calls = %d, want 2", calls)
	}
	for id, row := range codeartsRows(t, stateFile) {
		if row.CreditStreak != 0 || row.CreditCoolUntil != 0 {
			t.Fatalf("%s credit ladder touched by PoolBusy: %+v", id, row)
		}
	}
	// Let the two in-flight turns finish: both must be 200 SSE answers.
	close(upstream.release)
	wg.Wait()
	for i, rec := range recorders {
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "served-AKA") {
			t.Fatalf("in-flight turn %d: status=%d body=%s", i, rec.Code, rec.Body.String())
		}
	}
	// Seats refunded: the next request is served.
	after := postCodeArtsChat(t, srv)
	if after.Code != http.StatusOK || !strings.Contains(after.Body.String(), "served-AKA") {
		t.Fatalf("turn after release: status=%d body=%s", after.Code, after.Body.String())
	}
	if calls, _ := upstream.snapshot(); calls != 3 {
		t.Fatalf("upstream calls = %d, want 3", calls)
	}
}

// TestCodeArtsHTTPSaturatedBundleSeatAnswers502PoolBusy: the no-state-file
// bundle sender shares one seat table per provider across requests; its
// saturated turn is presented identically (502 pool_busy upstream_error) and
// never reaches upstream.
func TestCodeArtsHTTPSaturatedBundleSeatAnswers502PoolBusy(t *testing.T) {
	shrinkCodeartsSeatWait(t)
	upstream := newBlockingCodeartsUpstream()
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	srv := codeartsServerWithUpstream(t, t.TempDir(), "", nil, server.URL, false)

	var wg sync.WaitGroup
	recorders := make([]*httptest.ResponseRecorder, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			recorders[index] = postCodeArtsChat(t, srv)
		}(i)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-upstream.arrived:
		case <-time.After(3 * time.Second):
			t.Fatal("two bundle turns did not reach the upstream")
		}
	}
	busy := postCodeArtsChat(t, srv)
	if busy.Code != http.StatusBadGateway {
		t.Fatalf("busy status = %d, want 502 (body %s)", busy.Code, busy.Body.String())
	}
	envelope, _ := decodeErrorEnvelope(t, busy)["error"].(map[string]any)
	if envelope == nil || envelope["code"] != "pool_busy" || envelope["type"] != "upstream_error" ||
		envelope["message"] != "CodeArts 账号并发已满（2/2），请稍后重试" {
		t.Fatalf("envelope = %#v", envelope)
	}
	if got := busy.Header().Get("Retry-After"); got != "" {
		t.Fatalf("Retry-After leaked: %q", got)
	}
	if calls, _ := upstream.snapshot(); calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
	close(upstream.release)
	wg.Wait()
	for i, rec := range recorders {
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "served-AKBUNDLE") {
			t.Fatalf("in-flight bundle turn %d: status=%d body=%s", i, rec.Code, rec.Body.String())
		}
	}
	after := postCodeArtsChat(t, srv)
	if after.Code != http.StatusOK || !strings.Contains(after.Body.String(), "served-AKBUNDLE") {
		t.Fatalf("bundle turn after release: status=%d body=%s", after.Code, after.Body.String())
	}
	if calls, _ := upstream.snapshot(); calls != 3 {
		t.Fatalf("upstream calls = %d, want 3", calls)
	}
}
