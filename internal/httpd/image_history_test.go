package httpd

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func imageChatBody(t *testing.T, turns int) []byte {
	t.Helper()
	messages := []any{}
	for index := 0; index < turns; index++ {
		messages = append(messages,
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": "turn " + string(rune('0'+index))},
					map[string]any{"type": "image_url", "image_url": map[string]any{
						"url": "data:image/png;base64,AAAA" + string(rune('0'+index)),
					}},
				},
			},
			map[string]any{"role": "assistant", "content": "ok " + string(rune('0'+index))},
		)
	}
	raw, err := json.Marshal(map[string]any{"model": "glm-5.3", "stream": true, "messages": messages})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestImageHistoryTrimsBeforeForwarding(t *testing.T) {
	srv, transport, settings := commitHTTPGuardServer(t, commitTextSSE("done"))
	rec := postChat(t, srv, imageChatBody(t, 3))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	requests := transport.requests()
	if len(requests) != 1 {
		t.Fatalf("upstream calls = %d, want 1", len(requests))
	}
	if got := strings.Count(requests[0], `"type":"image_url"`); got != 2 {
		t.Fatalf("image_url parts in upstream body = %d, want 2 (oldest turn dropped)\n%s", got, requests[0])
	}
	if !strings.Contains(requests[0], "已按历史上文保留轮次省略") {
		t.Fatalf("dropped-note missing from upstream body: %s", requests[0])
	}

	settings.UpdateFrom(map[string]any{"image_retain_rounds": 0})
	transport.bodies = nil
	rec = postChat(t, srv, imageChatBody(t, 3))
	if rec.Code != http.StatusOK {
		t.Fatalf("second status = %d, body %s", rec.Code, rec.Body.String())
	}
	requests = transport.requests()
	if got := strings.Count(requests[0], `"type":"image_url"`); got != 3 {
		t.Fatalf("image_url parts with switch off = %d, want 3\n%s", got, requests[0])
	}
	if strings.Contains(requests[0], "省略") {
		t.Fatalf("note leaked with switch off: %s", requests[0])
	}
}
