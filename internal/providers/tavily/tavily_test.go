package tavily

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/search"
)

type fakeDoer struct {
	calls int
	fn    func(*http.Request) (*http.Response, error)
}

func (f *fakeDoer) Do(req *http.Request) (*http.Response, error) {
	f.calls++
	return f.fn(req)
}

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}
}

func isolateEnv(t *testing.T) {
	t.Helper()
	t.Setenv(KeyFileEnv, filepath.Join(t.TempDir(), "tavily.json"))
	t.Setenv(StateEnv, "")
	t.Setenv(KeyEnv, "")
	t.Setenv(DepthEnv, "")
	t.Setenv(TimeoutEnv, "")
	ResetPool()
	t.Cleanup(ResetPool)
}

func mustBody(t *testing.T, req *http.Request) map[string]any {
	t.Helper()
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func okPayload(results ...map[string]any) string {
	items := make([]any, 0, len(results))
	for _, row := range results {
		items = append(items, row)
	}
	raw, _ := json.Marshal(map[string]any{"results": items, "usage": map[string]any{"credits": 1}})
	return string(raw)
}

func TestRequestBodyShape(t *testing.T) {
	isolateEnv(t)
	var seen map[string]any
	doer := &fakeDoer{fn: func(req *http.Request) (*http.Response, error) {
		if !strings.HasPrefix(req.Header.Get("Authorization"), "Bearer ") {
			t.Errorf("authorization = %q", req.Header.Get("Authorization"))
		}
		seen = mustBody(t, req)
		return response(200, okPayload()), nil
	}}
	if _, err := SearchWith(" 你好 ", Options{APIKey: "tvly-explicit", MaxResults: 99}, doer); err != nil {
		t.Fatal(err)
	}
	if seen["query"] != "你好" || seen["search_depth"] != "basic" || seen["max_results"] != float64(20) {
		t.Fatalf("body = %v", seen)
	}
	for _, key := range []string{"include_answer", "include_raw_content", "include_images"} {
		if seen[key] != false {
			t.Errorf("%s = %v, want false", key, seen[key])
		}
	}
	for _, key := range []string{"include_favicon", "include_published_date", "include_usage"} {
		if seen[key] != true {
			t.Errorf("%s = %v, want true", key, seen[key])
		}
	}
	if _, present := seen["topic"]; present {
		t.Error("general topic must be omitted")
	}
	if _, present := seen["country"]; present {
		t.Error("empty country must be omitted")
	}
}

func TestBodyKnobs(t *testing.T) {
	news := buildBody("q", "advanced", 5, Options{
		Topic: "news", Country: "CN", Language: " zh ", IncludeDomains: []string{"a.com"},
		ExcludeDomains: []string{"b.com"}, TimeRange: "week",
	})
	if news["topic"] != "news" || news["time_range"] != "week" || news["language"] != "zh" {
		t.Fatalf("body = %v", news)
	}
	if _, present := news["country"]; present {
		t.Error("country must be withheld for news topic")
	}
	if news["max_results"] != 5 {
		t.Fatalf("max_results = %v", news["max_results"])
	}
	general := buildBody("q", "basic", 0, Options{Country: " US "})
	if general["country"] != "us" {
		t.Fatalf("country = %v", general["country"])
	}
	if general["max_results"] != 1 {
		t.Fatalf("max_results floor = %v", general["max_results"])
	}
	zero, high := 0, 721
	inRange := buildBody("q", "basic", 3, Options{MaxAgeHours: &zero})
	if inRange["max_age_hours"] != 0 {
		t.Fatalf("max_age_hours = %v", inRange["max_age_hours"])
	}
	outRange := buildBody("q", "basic", 3, Options{MaxAgeHours: &high})
	if _, present := outRange["max_age_hours"]; present {
		t.Error("out-of-range max_age_hours must not be sent")
	}
}

func TestEmptyQueryAndMissingKey(t *testing.T) {
	isolateEnv(t)
	doer := &fakeDoer{fn: func(*http.Request) (*http.Response, error) { t.Fatal("network reached"); return nil, nil }}
	if _, err := SearchWith("   ", Options{}, doer); err == nil || err.(*search.Error).Retryable || !strings.Contains(err.Error(), "query must not be empty") {
		t.Fatalf("empty query error = %v", err)
	}
	if _, err := SearchWith("q", Options{}, doer); err == nil || !strings.Contains(err.Error(), "no Tavily API key") {
		t.Fatalf("missing key error = %v", err)
	}
	if doer.calls != 0 {
		t.Fatal("network called before validation")
	}
}

func TestResultMappingAndCaps(t *testing.T) {
	isolateEnv(t)
	long := strings.Repeat("字", 20)
	payload := okPayload(
		map[string]any{"url": "https://www.example.com/a?x=1", "title": "Example", "content": long, "published_date": "2026-12-14", "favicon": "https://www.example.com/fav.ico"},
		map[string]any{"url": "http://example.com/a?x=1", "title": "dup spelling"},
		map[string]any{"url": "https://other.com/b"},
		map[string]any{"title": "no url"},
	)
	doer := &fakeDoer{fn: func(*http.Request) (*http.Response, error) { return response(200, payload), nil }}
	result, err := SearchWith("最新", Options{APIKey: "k", MaxContentChars: 5}, doer)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Results) != 2 {
		t.Fatalf("results = %d, want 2 (dedupe + drop missing url)", len(result.Results))
	}
	first := result.Results[0]
	if first.Title != "Example" || first.Site == nil || *first.Site != "example.com" || first.Source == nil || *first.Source != "tavily" {
		t.Fatalf("first = %+v", first)
	}
	if first.Content == nil || *first.Content != "字字字字字" || !first.ContentTruncated || first.Snippet != first.Content {
		t.Fatalf("content cap = %v truncated=%v", first.Content, first.ContentTruncated)
	}
	if first.PublishedDate == nil || *first.PublishedDate != "2026-12-14" || first.Favicon == nil || *first.Favicon != "https://www.example.com/fav.ico" {
		t.Fatalf("metadata = %+v", first)
	}
	if second := result.Results[1]; second.Title != "https://other.com/b" || second.Site == nil || *second.Site != "other.com" {
		t.Fatalf("second = %+v", second)
	}
	if result.Object != search.ObjectSearch || result.Query == nil || *result.Query != "最新" {
		t.Fatalf("envelope = %+v", result)
	}
}

func TestPerSiteCapAndQueryStringDistinct(t *testing.T) {
	isolateEnv(t)
	payload := okPayload(
		map[string]any{"url": "https://same.com/1"},
		map[string]any{"url": "https://same.com/2"},
		map[string]any{"url": "https://same.com/3"},
		map[string]any{"url": "https://same.com/4"},
	)
	doer := &fakeDoer{fn: func(*http.Request) (*http.Response, error) { return response(200, payload), nil }}
	result, err := SearchWith("q", Options{APIKey: "k"}, doer)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Results) != MaxHitsPerSite {
		t.Fatalf("results = %d, want %d", len(result.Results), MaxHitsPerSite)
	}

	distinct := okPayload(
		map[string]any{"url": "https://same.com/a?x=1"},
		map[string]any{"url": "https://same.com/a?x=2"},
	)
	doer = &fakeDoer{fn: func(*http.Request) (*http.Response, error) { return response(200, distinct), nil }}
	result, err = SearchWith("q", Options{APIKey: "k"}, doer)
	if err != nil || len(result.Results) != 2 {
		t.Fatalf("query strings merged: %+v %v", result, err)
	}
}

func TestStatusMapping(t *testing.T) {
	isolateEnv(t)
	cases := []struct {
		status    int
		retryable bool
		contains  string
	}{
		{401, false, "rejected the API key"},
		{429, true, "rate limit"},
		{432, true, "plan limit"},
		{400, false, "rejected the request"},
		{422, false, "rejected the request"},
		{500, true, "upstream HTTP 500"},
	}
	for _, item := range cases {
		body := `{"detail":"bad field"}`
		doer := &fakeDoer{fn: func(*http.Request) (*http.Response, error) { return response(item.status, body), nil }}
		_, err := SearchWith("q", Options{APIKey: "k"}, doer)
		if err == nil {
			t.Fatalf("status %d: expected error", item.status)
		}
		searchErr := err.(*search.Error)
		if searchErr.Retryable != item.retryable || !strings.Contains(searchErr.Message, item.contains) {
			t.Errorf("status %d: %v", item.status, searchErr)
		}
	}
}

func TestTimeoutTransportAndNonJSON(t *testing.T) {
	isolateEnv(t)
	timeout := &fakeDoer{fn: func(*http.Request) (*http.Response, error) { return nil, timeoutErr{} }}
	_, err := SearchWith("q", Options{APIKey: "k"}, timeout)
	if err == nil || err.(*search.Error).Retryable != true || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("timeout err = %v", err)
	}
	transport := &fakeDoer{fn: func(*http.Request) (*http.Response, error) { return nil, errors.New("boom") }}
	_, err = SearchWith("q", Options{APIKey: "k"}, transport)
	if err == nil || !strings.Contains(err.Error(), "transport failed") {
		t.Fatalf("transport err = %v", err)
	}
	nonJSON := &fakeDoer{fn: func(*http.Request) (*http.Response, error) { return response(200, "not json"), nil }}
	_, err = SearchWith("q", Options{APIKey: "k"}, nonJSON)
	if err == nil || err.(*search.Error).Retryable || !strings.Contains(err.Error(), "non-JSON") {
		t.Fatalf("non-json err = %v", err)
	}
	unexpected := &fakeDoer{fn: func(*http.Request) (*http.Response, error) { return response(200, "[1,2]"), nil }}
	_, err = SearchWith("q", Options{APIKey: "k"}, unexpected)
	if err == nil || !strings.Contains(err.Error(), "unexpected body") {
		t.Fatalf("unexpected err = %v", err)
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

func TestKeyPoolSpreadsLeastUsedAndPersists(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "usage.json")
	now := float64(1767225600) // 2026-01-01 UTC
	clock := func() float64 { return now }
	pool := NewKeyPool([]string{"k1", "k2", "k3"}, state, 1000, clock)
	order := []string{}
	for i := 0; i < 6; i++ {
		key, err := pool.Acquire(1)
		if err != nil {
			t.Fatal(err)
		}
		order = append(order, key)
	}
	if strings.Join(order, ",") != "k1,k2,k3,k1,k2,k3" {
		t.Fatalf("rotation order = %v", order)
	}
	reloaded := NewKeyPool([]string{"k1", "k2", "k3"}, state, 1000, clock)
	if reloaded.Used("k1") != 2 || reloaded.Used("k2") != 2 {
		t.Fatalf("usage not persisted: %+v", reloaded.usage)
	}
	// Month rollover resets the counters.
	now += 32 * 24 * 3600
	if pool.Used("k1") != 0 {
		t.Fatalf("new month usage = %d, want 0", pool.Used("k1"))
	}
}

func TestKeyPoolQuotaRetireRefundAndSnapshot(t *testing.T) {
	dir := t.TempDir()
	clock := func() float64 { return float64(1767225600) }
	pool := NewKeyPool([]string{"tvly-1234567890abcdef-9999", "k2"}, filepath.Join(dir, "u.json"), 2, clock)
	if _, err := pool.Acquire(1); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Acquire(1); err != nil {
		t.Fatal(err)
	}
	// k1 and k2 both at 1; k1 (first) picked next -> reaches quota 2.
	if _, err := pool.Acquire(1); err != nil {
		t.Fatal(err)
	}
	if !pool.Exhausted("tvly-1234567890abcdef-9999") {
		t.Fatal("k1 should be exhausted")
	}
	pool.Refund("tvly-1234567890abcdef-9999")
	if pool.Exhausted("tvly-1234567890abcdef-9999") {
		t.Fatal("refund did not release a credit")
	}
	pool.Retire("k2")
	snapshot := pool.Snapshot()
	if len(snapshot) != 2 {
		t.Fatalf("snapshot = %v", snapshot)
	}
	if snapshot[0]["key"] != "tvly-1234567...9999" || snapshot[1]["retired"] != true {
		t.Fatalf("snapshot mask/flags = %v", snapshot)
	}
	pool.Retire("tvly-1234567890abcdef-9999")
	if _, err := pool.Acquire(1); err == nil || !strings.Contains(err.Error(), "every Tavily key is retired") {
		t.Fatalf("all retired error = %v", err)
	}
	spent := NewKeyPool([]string{"k1"}, filepath.Join(dir, "u2.json"), 1, clock)
	_, _ = spent.Acquire(1)
	if _, err := spent.Acquire(1); err == nil || !strings.Contains(err.Error(), "monthly quota") {
		t.Fatalf("quota error = %v", err)
	}
}

func TestSearchRotatesSettlesAndRetiresKeys(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "tavily.json")
	if err := os.WriteFile(keyFile, []byte(`{"api_keys":["k1","k2"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(KeyFileEnv, keyFile)
	t.Setenv(StateEnv, filepath.Join(dir, "state.json"))
	ResetPool()
	t.Cleanup(ResetPool)

	seen := []string{}
	status := 200
	doer := &fakeDoer{fn: func(req *http.Request) (*http.Response, error) {
		seen = append(seen, strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "))
		if status == 401 {
			return response(401, "{}"), nil
		}
		return response(200, okPayload(map[string]any{"url": "https://a.com/"})), nil
	}}
	for i := 0; i < 2; i++ {
		if _, err := SearchWith("q", Options{}, doer); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(seen, ",") != "k1,k2" {
		t.Fatalf("rotation = %v", seen)
	}

	// 401 retires the key; the next call uses the other one.
	ResetPool()
	status = 401
	seen = nil
	if _, err := SearchWith("q", Options{}, doer); err == nil {
		t.Fatal("401 should fail")
	}
	status = 200
	if _, err := SearchWith("q", Options{}, doer); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || seen[0] != "k1" || seen[1] != "k2" {
		t.Fatalf("after 401 rotation = %v", seen)
	}

	// Advanced depth counts two credits and response usage corrects the guess.
	ResetPool()
	t.Setenv(DepthEnv, "advanced")
	doer2 := &fakeDoer{fn: func(req *http.Request) (*http.Response, error) {
		body := mustBody(t, req)
		if body["search_depth"] != "advanced" {
			t.Errorf("depth = %v", body["search_depth"])
		}
		return response(200, `{"results":[],"usage":{"credits":2}}`), nil
	}}
	if _, err := SearchWith("q", Options{}, doer2); err != nil {
		t.Fatal(err)
	}
	snapshot := Pool().Snapshot()
	if len(snapshot) != 2 || snapshot[1]["used"] != 2 {
		t.Fatalf("settled usage = %v", snapshot)
	}
}

func TestLoadKeysFileWinsAndDedupes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tavily.json")
	if err := os.WriteFile(path, []byte(`{"api_keys":["a","b","a"],"api_key":"single"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(KeyFileEnv, path)
	t.Setenv(KeyEnv, "env-key")
	keys := LoadKeys()
	if strings.Join(keys, ",") != "single,a,b" {
		t.Fatalf("keys = %v", keys)
	}
	if LoadKey() != "single" {
		t.Fatal("LoadKey mismatch")
	}
	t.Setenv(KeyFileEnv, filepath.Join(dir, "missing.json"))
	t.Setenv(KeyEnv, " env-key ")
	if keys := LoadKeys(); len(keys) != 1 || keys[0] != "env-key" {
		t.Fatalf("env fallback = %v", keys)
	}
}
