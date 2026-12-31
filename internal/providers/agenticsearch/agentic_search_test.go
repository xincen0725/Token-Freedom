package agenticsearch

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/search"
)

func writeAccount(t *testing.T, dir, name string, overrides map[string]any) {
	t.Helper()
	data := map[string]any{
		"uid": name, "domain": "www.workbuddy.ai", "realm": "intl",
		"accessToken": "tok", "expiresAt": float64(time.Now().Unix() + 3600), "enabled": true,
	}
	for key, value := range overrides {
		data[key] = value
	}
	raw, _ := json.Marshal(data)
	if err := os.WriteFile(filepath.Join(dir, name+".json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadAccountsFilters(t *testing.T) {
	dir := t.TempDir()
	writeAccount(t, dir, "good", nil)
	writeAccount(t, dir, "expired", map[string]any{"expiresAt": float64(time.Now().Unix() - 10)})
	writeAccount(t, dir, "off", map[string]any{"enabled": false})
	writeAccount(t, dir, "notoken", map[string]any{"accessToken": ""})
	if err := os.WriteFile(filepath.Join(dir, "broken.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	usable := LoadAccounts(dir)
	if len(usable) != 1 || usable[0]["uid"] != "good" {
		t.Fatalf("usable = %v", usable)
	}
	if LoadAccounts(filepath.Join(dir, "nope")) != nil {
		t.Fatal("missing dir must be empty")
	}
}

func TestSearchResultMappingAndRetries(t *testing.T) {
	text := "综述正文 [一](https://a.test/1) [二](https://b.test/2)"
	calls := 0
	run := func(account map[string]any, query string, timeout float64) (string, error) {
		calls++
		return text, nil
	}
	result, err := SearchWithRunner("测试查询", []map[string]any{{"uid": "a"}}, 0, 0, run)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Results) != 2 {
		t.Fatalf("results = %d", len(result.Results))
	}
	if result.Results[0].Content == nil || *result.Results[0].Content != text || result.Results[0].URL != "https://a.test/1" {
		t.Fatalf("first result = %+v", result.Results[0])
	}
	if result.Results[1].Content != nil || result.Results[1].URL != "https://b.test/2" {
		t.Fatalf("second result = %+v", result.Results[1])
	}

	// No sources: title says no sources cited and URL is empty string.
	noLink := "没有任何链接的综述"
	result, err = SearchWithRunner("测试查询", []map[string]any{{"uid": "a"}}, 0, 0, func(map[string]any, string, float64) (string, error) {
		return noLink, nil
	})
	if err != nil || len(result.Results) != 1 || result.Results[0].URL != "" {
		t.Fatalf("no-link result = %+v %v", result, err)
	}
	if *result.Results[0].Content != noLink {
		t.Fatalf("no-link content = %v", result.Results[0].Content)
	}

	// 401 on first account retries next.
	attempts := 0
	result, err = SearchWithRunner("测试查询", []map[string]any{{"uid": "a"}, {"uid": "b"}}, 0, 0, func(account map[string]any, q string, t float64) (string, error) {
		attempts++
		if attempts == 1 {
			return "", search.NewError("rejected", true)
		}
		return "好", nil
	})
	if err != nil || attempts != 2 || *result.Results[0].Content != "好" {
		t.Fatalf("retry result = %+v %v attempts=%d", result, err, attempts)
	}

	// Non-retryable stops on the first account.
	attempts = 0
	_, err = SearchWithRunner("测试查询", []map[string]any{{"uid": "a"}, {"uid": "b"}}, 0, 0, func(map[string]any, string, float64) (string, error) {
		attempts++
		return "", search.NewError("empty synthesis", false)
	})
	if err == nil || attempts != 1 {
		t.Fatalf("non-retryable attempts = %d err=%v", attempts, err)
	}

	// Short query and empty accounts.
	if _, err := SearchWithRunner("x", []map[string]any{{"uid": "a"}}, 0, 0, run); err == nil {
		t.Fatal("short query accepted")
	}
	if _, err := SearchWithRunner("测试查询", []map[string]any{}, 0, 0, run); err == nil {
		t.Fatal("empty accounts accepted")
	}
}

func TestSSEStreamingEndToEndWithFakeTransport(t *testing.T) {
	transport := &fakeAgenticTransport{
		status: 200,
		chunks: [][]byte{
			[]byte("event: thinking\ndata: {\"thought\":\"...\"}\n\n"),
			[]byte("event: done\ndata: {\"synthesis\":{\"content\":\"<selected-refs>x</selected-refs>最终结论\"}}\n\n"),
		},
	}
	result, err := Search("测试查询", []map[string]any{{"domain": "www.workbuddy.ai", "accessToken": "tok", "realm": "intl"}}, 5, 100, transport)
	if err != nil {
		t.Fatal(err)
	}
	if result.Results[0].Content == nil || *result.Results[0].Content != "最终结论" {
		t.Fatalf("synthesis = %+v", result.Results[0])
	}
}

type fakeAgenticTransport struct {
	status int
	chunks [][]byte
}

func (f *fakeAgenticTransport) StreamPost(url string, headers map[string]string, body []byte, timeout time.Duration) (int, [][]byte, error) {
	return f.status, f.chunks, nil
}
