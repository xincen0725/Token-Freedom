package service

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
	"github.com/xincen0725/token-freedom/internal/core/search"
)

func prefetchRequest(content string) contracts.CanonicalRequest {
	text := content
	return contracts.CanonicalRequest{
		Model:    "glm-5.3",
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: &text}},
	}
}

func prefetchSettings(t *testing.T) (*runtimesettings.Settings, *Registry) {
	t.Helper()
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	return settings, NewRegistry(nil, settings, "")
}

func TestPrefetchOffByDefault(t *testing.T) {
	_, registry := prefetchSettings(t)
	called := 0
	registry.PrefetchSearch = func(string, int) (search.Response, error) {
		called++
		return search.Response{}, nil
	}
	updated := registry.applyPrefetchSearch(prefetchRequest("最新的 Python 版本是多少"))
	if called != 0 || len(updated.Messages) != 1 {
		t.Fatalf("prefetch ran while off: calls=%d messages=%d", called, len(updated.Messages))
	}
}

func TestPrefetchAppendsResultAndKeepsOriginal(t *testing.T) {
	settings, registry := prefetchSettings(t)
	settings.UpdateFrom(map[string]any{"search_prefetch_enabled": true})
	var gotQuery string
	var gotMax int
	registry.PrefetchSearch = func(query string, maxResults int) (search.Response, error) {
		gotQuery, gotMax = query, maxResults
		return search.Response{Object: search.ObjectSearch, Results: []search.ResultItem{
			{Title: "Python 3.14 发布", URL: "https://example.test/news", Content: func() *string { s := "新版本内容"; return &s }()},
		}}, nil
	}
	request := prefetchRequest("最新的 Python 版本是多少")
	updated := registry.applyPrefetchSearch(request)

	if gotQuery != "最新的 Python 版本是多少" || gotMax != 5 {
		t.Fatalf("search call = %q %d", gotQuery, gotMax)
	}
	if len(updated.Messages) != 2 || len(request.Messages) != 1 {
		t.Fatalf("messages = %d, original = %d", len(updated.Messages), len(request.Messages))
	}
	last := updated.Messages[1]
	if last.Role != contracts.RoleUser || !strings.Contains(last.Text(), "检索词：最新的 Python 版本是多少") {
		t.Fatalf("prefetch message = %+v", last)
	}
	for _, want := range []string{"Python 3.14 发布", "https://example.test/news", "新版本内容"} {
		if !strings.Contains(last.Text(), want) {
			t.Errorf("prefetch block missing %q", want)
		}
	}
}

func TestPrefetchFailureLeavesRequestAlone(t *testing.T) {
	settings, registry := prefetchSettings(t)
	settings.UpdateFrom(map[string]any{"search_prefetch_enabled": true})
	registry.PrefetchSearch = func(string, int) (search.Response, error) {
		return search.Response{}, errors.New("upstream down")
	}
	updated := registry.applyPrefetchSearch(prefetchRequest("最新的 Python 版本是多少"))
	if len(updated.Messages) != 1 {
		t.Fatal("failed search modified the request")
	}
}

func TestPrefetchSkipsNonFreshAndUsesUserQueryTag(t *testing.T) {
	settings, registry := prefetchSettings(t)
	settings.UpdateFrom(map[string]any{"search_prefetch_enabled": true})
	calls := 0
	var gotQuery string
	registry.PrefetchSearch = func(query string, _ int) (search.Response, error) {
		calls++
		gotQuery = query
		return search.Response{Results: []search.ResultItem{{Title: "t", URL: "https://e.test"}}}, nil
	}
	if updated := registry.applyPrefetchSearch(prefetchRequest("1 + 1 = 2")); len(updated.Messages) != 1 || calls != 0 {
		t.Fatal("ordinary text triggered search")
	}

	wrapped := "<system-reminder data-role=\"message-queue\">\n<user_query>最新的 Python 版本是多少</user_query>" +
		"Address this before completing your current task. </system-reminder>"
	updated := registry.applyPrefetchSearch(prefetchRequest(wrapped))
	if calls != 1 || gotQuery != "最新的 Python 版本是多少" || len(updated.Messages) != 2 {
		t.Fatalf("wrapper query = %q calls=%d messages=%d", gotQuery, calls, len(updated.Messages))
	}
}

func TestPrefetchCutsOverlongQuery(t *testing.T) {
	settings, registry := prefetchSettings(t)
	settings.UpdateFrom(map[string]any{"search_prefetch_enabled": true})
	var seen string
	registry.PrefetchSearch = func(query string, _ int) (search.Response, error) {
		seen = query
		return search.Response{}, nil
	}
	long := "最新的进展" + strings.Repeat("背景资料", 300)
	registry.applyPrefetchSearch(prefetchRequest(long))
	if runes := []rune(seen); len(runes) > 400 {
		t.Fatalf("query length = %d, want <= 400", len(runes))
	}
	if seen == "" {
		t.Fatal("search not called")
	}
}

func TestPrefetchNilSettingsAndNoUserMessage(t *testing.T) {
	registry := NewRegistry(nil, nil, "")
	if updated := registry.applyPrefetchSearch(prefetchRequest("最新的版本")); len(updated.Messages) != 1 {
		t.Fatal("nil settings prefetched")
	}
	settings, registry := prefetchSettings(t)
	settings.UpdateFrom(map[string]any{"search_prefetch_enabled": true})
	called := 0
	registry.PrefetchSearch = func(string, int) (search.Response, error) {
		called++
		return search.Response{}, nil
	}
	system := "sys"
	request := contracts.CanonicalRequest{Model: "m", Messages: []contracts.Message{{Role: contracts.RoleSystem, Content: &system}}}
	if updated := registry.applyPrefetchSearch(request); len(updated.Messages) != 1 || called != 0 {
		t.Fatalf("no-user request prefetched: calls=%d", called)
	}
}
