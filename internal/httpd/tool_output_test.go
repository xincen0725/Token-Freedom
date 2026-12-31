package httpd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func toolOutputListing(count int) string {
	rows := []string{fmt.Sprintf("total %d", count*4096)}
	rows = append(rows,
		"drwxr-xr-x  2 u u  4096 Jan  5 10:00 src",
		"drwxr-xr-x  9 u u  4096 Jan  5 10:00 .git",
	)
	for index := 0; index < count; index++ {
		rows = append(rows, fmt.Sprintf("-rw-r--r--  1 u u  4096 Jan  5 10:00 file%02d.py", index))
	}
	return strings.Join(rows, "\n")
}

func toolOutputChatBody(t *testing.T, listing string) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"model":  "glm-5.3",
		"stream": true,
		"messages": []any{
			map[string]any{"role": "user", "content": "看下目录"},
			map[string]any{
				"role": "assistant", "content": nil,
				"tool_calls": []any{map[string]any{
					"id": "c1", "type": "function",
					"function": map[string]any{"name": "shell", "arguments": "{}"},
				}},
			},
			map[string]any{"role": "tool", "tool_call_id": "c1", "content": listing},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func upstreamToolContent(t *testing.T, body string) string {
	t.Helper()
	var payload struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("decode upstream body: %v", err)
	}
	for _, message := range payload.Messages {
		if message["role"] == "tool" {
			content, _ := message["content"].(string)
			return content
		}
	}
	t.Fatalf("no tool message in upstream body: %s", body)
	return ""
}

func TestToolOutputCompressionReachesUpstreamOnChatRoute(t *testing.T) {
	srv, transport, settings := commitHTTPGuardServer(t, commitTextSSE("done"))
	listing := toolOutputListing(60)
	rec := postChat(t, srv, toolOutputChatBody(t, listing))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	content := upstreamToolContent(t, transport.requests()[0])
	if !strings.Contains(content, "Summary:") {
		t.Fatalf("tool result not compressed upstream: %q", content[:80])
	}

	settings.UpdateFrom(map[string]any{"tool_output_compress_enabled": false})
	transport.bodies = nil
	rec = postChat(t, srv, toolOutputChatBody(t, listing))
	if rec.Code != http.StatusOK {
		t.Fatalf("second status = %d, body %s", rec.Code, rec.Body.String())
	}
	if got := upstreamToolContent(t, transport.requests()[0]); got != listing {
		t.Fatalf("compress off but content changed: %q", got[:80])
	}
}
