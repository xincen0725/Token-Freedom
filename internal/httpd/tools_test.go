package httpd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/search"
	"github.com/xincen0725/token-freedom/internal/providers/tavily"
)

func TestTavilyToolEndpointContract(t *testing.T) {
	orig := TavilySearchFunc
	t.Cleanup(func() { TavilySearchFunc = orig })

	var gotQuery string
	var gotOpts tavily.Options
	TavilySearchFunc = func(query string, opts tavily.Options) (search.Response, error) {
		gotQuery, gotOpts = query, opts
		q := query
		return search.Response{Object: search.ObjectSearch, Query: &q, Results: []search.ResultItem{{Title: "A", URL: "https://e.test/a"}}}, nil
	}

	srv := &Server{Config: Config{APIKeys: []string{"k"}}}
	// Missing/wrong auth -> 401.
	req, _ := http.NewRequest("POST", "/v1/tools/tavily_search", strings.NewReader(`{"query":"hi"}`))
	req.RemoteAddr = "127.0.0.1:1234"
	rec := doAuth(t, srv, "POST", "/v1/tools/tavily_search", `{}`, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for missing API key, got %d", rec.Code)
	}
	_ = req

	// Query required -> 400.
	rec = doAuth(t, srv, "POST", "/v1/tools/tavily_search", `{}`, "Bearer k")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "query is required") {
		t.Fatalf("missing query = %d %s", rec.Code, rec.Body.String())
	}

	// Full mapping: max_results capped at 20, explicit key forwarded.
	rec = doAuth(t, srv, "POST", "/v1/tools/tavily_search", `{"query":" hello ","api_key":"explicit","max_results":99,"search_depth":"advanced","max_age_hours":24}`, "Bearer k")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	if gotQuery != "hello" || gotOpts.APIKey != "explicit" || gotOpts.MaxResults != 20 || gotOpts.SearchDepth != "advanced" {
		t.Fatalf("opts = %+v", gotOpts)
	}
	if gotOpts.MaxAgeHours == nil || *gotOpts.MaxAgeHours != 24 {
		t.Fatalf("max_age_hours = %v", gotOpts.MaxAgeHours)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["object"] != "web_search_result" {
		t.Fatalf("body = %+v", body)
	}
	rows := body["results"].([]any)
	first := rows[0].(map[string]any)
	if _, present := first["published_date"]; !present || first["published_date"] != nil {
		t.Fatalf("absent optional field must be JSON null (legacy shape): %v", first)
	}

	// Retryable error -> 502 search_upstream_failed; non-retryable -> 400 search_failed.
	TavilySearchFunc = func(string, tavily.Options) (search.Response, error) {
		return search.Response{}, search.NewError("rate limit", true)
	}
	rec = doAuth(t, srv, "POST", "/v1/tools/tavily_search", `{"query":"hello"}`, "Bearer k")
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "search_upstream_failed") {
		t.Fatalf("retryable = %d %s", rec.Code, rec.Body.String())
	}
	TavilySearchFunc = func(string, tavily.Options) (search.Response, error) {
		return search.Response{}, search.NewError("bad key", false)
	}
	rec = doAuth(t, srv, "POST", "/v1/tools/tavily_search", `{"query":"hello"}`, "Bearer k")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "search_failed") {
		t.Fatalf("non-retryable = %d %s", rec.Code, rec.Body.String())
	}
}

func TestAgenticToolEndpointContract(t *testing.T) {
	orig := AgenticSearchFunc
	t.Cleanup(func() { AgenticSearchFunc = orig })

	gotQuery := ""
	AgenticSearchFunc = func(query string) (search.Response, error) {
		gotQuery = query
		return search.Response{Object: search.ObjectSearch, Results: []search.ResultItem{{Title: "sum", Content: search.StrPtr("answer")}}}, nil
	}
	srv := &Server{}
	rec := do(t, srv, "POST", "/v1/tools/agentic_search", `{"query":"最新进展"}`)
	if rec.Code != http.StatusOK || gotQuery != "最新进展" {
		t.Fatalf("status=%d query=%q body=%s", rec.Code, gotQuery, rec.Body.String())
	}

	rec = do(t, srv, "POST", "/v1/tools/agentic_search", `{}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing query status = %d", rec.Code)
	}

	AgenticSearchFunc = func(string) (search.Response, error) {
		return search.Response{}, search.NewError("no accounts", true)
	}
	rec = do(t, srv, "POST", "/v1/tools/agentic_search", `{"query":"最新进展"}`)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "search_upstream_failed") {
		t.Fatalf("upstream error = %d %s", rec.Code, rec.Body.String())
	}
}

func doAuth(t *testing.T, srv *Server, method, path, body, auth string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:1234"
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}
