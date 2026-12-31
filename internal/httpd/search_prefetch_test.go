package httpd

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/search"
)

func prefetchChatBody(t *testing.T, content string) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"model":    "glm-5.3",
		"stream":   true,
		"messages": []any{map[string]any{"role": "user", "content": content}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestSearchPrefetchReachesUpstreamOnChatRoute(t *testing.T) {
	srv, transport, settings := commitHTTPGuardServer(t, commitTextSSE("done"))
	calls := 0
	srv.Registry.PrefetchSearch = func(query string, maxResults int) (search.Response, error) {
		calls++
		if query != "最新的 Python 版本是多少" || maxResults != 5 {
			t.Errorf("search call = %q %d", query, maxResults)
		}
		return search.Response{Results: []search.ResultItem{
			{Title: "Python 新版本", URL: "https://example.test/py", Content: search.StrPtr("发布说明")},
		}}, nil
	}
	settings.UpdateFrom(map[string]any{"search_prefetch_enabled": true})

	rec := postChat(t, srv, prefetchChatBody(t, "最新的 Python 版本是多少"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	if calls != 1 {
		t.Fatalf("search calls = %d, want 1", calls)
	}
	var payload struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal([]byte(transport.requests()[0]), &payload); err != nil {
		t.Fatalf("decode upstream body: %v", err)
	}
	if len(payload.Messages) != 2 {
		t.Fatalf("upstream messages = %d, want user + prefetch block", len(payload.Messages))
	}
	if payload.Messages[0]["content"] != "最新的 Python 版本是多少" {
		t.Fatalf("original message changed: %v", payload.Messages[0]["content"])
	}
	last, _ := payload.Messages[1]["content"].(string)
	if payload.Messages[1]["role"] != "user" || !strings.Contains(last, "检索词：最新的 Python 版本是多少") || !strings.Contains(last, "https://example.test/py") {
		t.Fatalf("prefetch block = %q", last)
	}

	settings.UpdateFrom(map[string]any{"search_prefetch_enabled": false})
	transport.bodies = nil
	calls = 0
	rec = postChat(t, srv, prefetchChatBody(t, "最新的 Python 版本是多少"))
	if rec.Code != http.StatusOK {
		t.Fatalf("second status = %d, body %s", rec.Code, rec.Body.String())
	}
	if calls != 0 || strings.Contains(transport.requests()[0], "检索词：") {
		t.Fatalf("prefetch ran with switch off (calls=%d): %s", calls, transport.requests()[0])
	}
}
