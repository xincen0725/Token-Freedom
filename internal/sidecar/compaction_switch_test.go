package sidecar

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/compactionguard"
	"github.com/xincen0725/token-freedom/internal/core/compactionreport"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// compactionSettings builds a RuntimeSettings with the compression switch on.
func compactionSettings(mode string) *RuntimeSettings {
	return &RuntimeSettings{
		CompressEnabled: true,
		CompressMode:    mode,
		CompressTrigger: 70,
		ToolsNameCase:   "client",
	}
}

// bigRequest returns a request whose history is far over the default trigger
// (15 messages x 40000 chars ~ 180000 estimated tokens).
func bigRequest() contracts.CanonicalRequest {
	request := contracts.CanonicalRequest{Model: "m1"}
	long := strings.Repeat("x", 40000)
	for index := 0; index < 15; index++ {
		request.Messages = append(request.Messages, contracts.Message{Role: contracts.RoleUser, Content: &long})
	}
	last := "last"
	request.Messages = append(request.Messages, contracts.Message{Role: contracts.RoleUser, Content: &last})
	return request
}

// TestSummaryModeCompactsThroughTheRealSummariser: the switch on summary
// mode asks the model for a handoff note on the same model and then sends
// the compacted history upstream.
func TestSummaryModeCompactsThroughTheRealSummariser(t *testing.T) {
	compactionreport.Reset()
	var bodies []map[string]any
	fake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		var decoded map[string]any
		_ = json.Unmarshal(body, &decoded)
		bodies = append(bodies, decoded)
		if stream, _ := decoded["stream"].(bool); !stream {
			return &Response{
				StatusCode: 200,
				Headers:    map[string]string{},
				Body:       []byte(`{"choices":[{"message":{"content":"## 目标\n把并发修好。"}}]}`),
			}, nil
		}
		return &Response{StatusCode: 200, Headers: map[string]string{}, Body: []byte(sseTwoChunks)}, nil
	}}
	client := New(testConfig(), []string{"k"}, fake, compactionSettings("summary"), "")
	if err := client.Stream(bigRequest(), func(contracts.CanonicalEvent) error { return nil }); err != nil {
		t.Fatalf("stream error: %v", err)
	}
	if len(bodies) != 2 {
		t.Fatalf("upstream calls = %d, want 2 (summariser + chat)", len(bodies))
	}
	summariser := bodies[0]
	if stream, _ := summariser["stream"].(bool); stream {
		t.Fatal("summariser call must be non-streaming")
	}
	if summariser["model"] != "m1" {
		t.Fatalf("summariser model = %v", summariser["model"])
	}
	if summariser["max_tokens"] != float64(4000) || summariser["temperature"] != 0.2 {
		t.Fatalf("summariser knobs = %v / %v", summariser["max_tokens"], summariser["temperature"])
	}
	if _, hasTools := summariser["tools"]; hasTools {
		t.Fatal("summariser call must send no tools")
	}
	chat := bodies[1]
	messages, _ := chat["messages"].([]any)
	if len(messages) != 9 {
		t.Fatalf("compacted messages = %d, want 9 (1 note + keep last 8)", len(messages))
	}
	note, _ := messages[0].(map[string]any)
	content, _ := note["content"].(string)
	if !strings.Contains(content, "更早的对话") || !strings.Contains(content, "把并发修好") {
		t.Fatalf("handoff note missing: %q", content)
	}
	if note["role"] != "user" {
		t.Fatalf("note role = %v", note["role"])
	}
	// The last message survives verbatim.
	lastMessage, _ := messages[len(messages)-1].(map[string]any)
	if lastMessage["content"] != "last" {
		t.Fatalf("tail message = %v", lastMessage["content"])
	}
	header := compactionreport.HeaderValue()
	if !strings.HasPrefix(header, "summary 16->9 msgs ") {
		t.Fatalf("report header = %q", header)
	}
}

// TestSummaryModeWithoutAChangeLeavesTheHistoryAlone: a short history is
// forwarded untouched, and no header is reported.
func TestSummaryModeShortHistoryLeavesItAlone(t *testing.T) {
	compactionreport.Reset()
	fake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		return &Response{StatusCode: 200, Headers: map[string]string{}, Body: []byte(sseTwoChunks)}, nil
	}}
	client := New(testConfig(), []string{"k"}, fake, compactionSettings("summary"), "")
	if err := client.Stream(testRequest(), func(contracts.CanonicalEvent) error { return nil }); err != nil {
		t.Fatalf("stream error: %v", err)
	}
	if len(fake.seen) != 1 {
		t.Fatalf("upstream calls = %d, want 1 (no summariser call)", len(fake.seen))
	}
	if got := compactionreport.HeaderValue(); got != "" {
		t.Fatalf("header = %q, want empty", got)
	}
}

// TestTheSwitchOffSendsTheHistoryUntouched: compression off means untouched,
// even a huge history.
func TestTheSwitchOffSendsTheHistoryUntouched(t *testing.T) {
	compactionreport.Reset()
	var captured map[string]any
	fake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		_ = json.Unmarshal(body, &captured)
		return &Response{StatusCode: 200, Headers: map[string]string{}, Body: []byte(sseTwoChunks)}, nil
	}}
	settings := compactionSettings("summary")
	settings.CompressEnabled = false
	client := New(testConfig(), []string{"k"}, fake, settings, "")
	if err := client.Stream(bigRequest(), func(contracts.CanonicalEvent) error { return nil }); err != nil {
		t.Fatalf("stream error: %v", err)
	}
	messages, _ := captured["messages"].([]any)
	if len(messages) != 16 {
		t.Fatalf("messages = %d, want 16 untouched", len(messages))
	}
	if got := compactionreport.HeaderValue(); got != "" {
		t.Fatalf("header = %q, want empty", got)
	}
}

// TestTruncateModeReportsWhatItDid: truncate mode keeps the message count
// and still reports the token saving with the truncate tier.
func TestTruncateModeReportsWhatItDid(t *testing.T) {
	compactionreport.Reset()
	var captured map[string]any
	fake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		_ = json.Unmarshal(body, &captured)
		return &Response{StatusCode: 200, Headers: map[string]string{}, Body: []byte(sseTwoChunks)}, nil
	}}
	client := New(testConfig(), []string{"k"}, fake, compactionSettings("truncate"), "")
	if err := client.Stream(bigRequest(), func(contracts.CanonicalEvent) error { return nil }); err != nil {
		t.Fatalf("stream error: %v", err)
	}
	messages, _ := captured["messages"].([]any)
	if len(messages) != 16 {
		t.Fatalf("truncate dropped messages: %d", len(messages))
	}
	// A truncate keeps every message, so Changed() is false by design and the
	// report is recorded with the token saving.
	report := compactionreport.Current()
	if report == nil || report.Tier != "truncate" {
		t.Fatalf("report = %+v", report)
	}
	if report.TokensAfter >= report.TokensBefore {
		t.Fatalf("tokens %d -> %d, want a saving", report.TokensBefore, report.TokensAfter)
	}
	if report.Header() != "" {
		t.Fatalf("a same-count truncate must not emit a header: %q", report.Header())
	}
}

// TestASuppressedScopeSkipsCompaction: while a summariser turn runs, the same
// client must not compact the summariser's own request.
func TestASuppressedScopeSkipsCompaction(t *testing.T) {
	compactionreport.Reset()
	client := New(testConfig(), []string{"k"}, nil, compactionSettings("summary"), "")
	request := bigRequest()
	body := ToOpenAIBody(request, nil)
	scope := &compactionguard.Scope{}
	var out map[string]any
	scope.Suppressing(func() {
		out = client.applySwitchesScope(body, nil, &request, nil, scope, nil)
	})
	messages, _ := out["messages"].([]map[string]any)
	if len(messages) != 16 {
		t.Fatalf("suppressed scope still compacted: %d messages", len(messages))
	}
	if got := compactionreport.HeaderValue(); got != "" {
		t.Fatalf("header = %q under suppression", got)
	}
}

// TestAFailedSummariserLeavesTheHistoryUnchanged: a summary that could not be
// produced must not silently become a truncation.
func TestAFailedSummariserLeavesTheHistoryUnchanged(t *testing.T) {
	compactionreport.Reset()
	var bodies []map[string]any
	fake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		var decoded map[string]any
		_ = json.Unmarshal(body, &decoded)
		bodies = append(bodies, decoded)
		if stream, _ := decoded["stream"].(bool); !stream {
			return &Response{StatusCode: 500, Headers: map[string]string{}, Body: []byte(`{"error":"boom"}`)}, nil
		}
		return &Response{StatusCode: 200, Headers: map[string]string{}, Body: []byte(sseTwoChunks)}, nil
	}}
	client := New(testConfig(), []string{"k"}, fake, compactionSettings("summary"), "")
	if err := client.Stream(bigRequest(), func(contracts.CanonicalEvent) error { return nil }); err != nil {
		t.Fatalf("stream error: %v", err)
	}
	if len(bodies) != 2 {
		t.Fatalf("upstream calls = %d, want 2", len(bodies))
	}
	messages, _ := bodies[1]["messages"].([]any)
	if len(messages) != 16 {
		t.Fatalf("history changed after a failed summary: %d messages", len(messages))
	}
	if got := compactionreport.HeaderValue(); got != "" {
		t.Fatalf("header = %q after a failed summary", got)
	}
}

// TestPerRequestReportSlotsAreIndependent: a caller passing its own report
// state sees the rewrite there, and the process-level slot stays empty.
func TestPerRequestReportSlotsAreIndependent(t *testing.T) {
	compactionreport.Reset()
	fake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		var decoded map[string]any
		_ = json.Unmarshal(body, &decoded)
		if stream, _ := decoded["stream"].(bool); !stream {
			return &Response{StatusCode: 200, Headers: map[string]string{}, Body: []byte(`{"choices":[{"message":{"content":"## 目标\n好"}}]}`)}, nil
		}
		return &Response{StatusCode: 200, Headers: map[string]string{}, Body: []byte(sseTwoChunks)}, nil
	}}
	client := New(testConfig(), []string{"k"}, fake, compactionSettings("summary"), "")
	state := &compactionreport.State{}
	if err := client.StreamWithReport(bigRequest(), func(contracts.CanonicalEvent) error { return nil }, state); err != nil {
		t.Fatalf("stream error: %v", err)
	}
	if !strings.HasPrefix(state.HeaderValue(), "summary 16->9") {
		t.Fatalf("request report = %q", state.HeaderValue())
	}
	if got := compactionreport.HeaderValue(); got != "" {
		t.Fatalf("process-level slot leaked: %q", got)
	}
}

// TestTheSummariserTurnDoesNotCompactItself: a summariser that goes back
// through the same client while suppressed must not recurse. The built-in
// summariser is a plain call, so this exercises the guard contract on the
// injected path.
func TestTheSummariserTurnDoesNotCompactItself(t *testing.T) {
	compactionreport.Reset()
	client := New(testConfig(), []string{"k"}, nil, compactionSettings("summary"), "")
	request := bigRequest()
	body := ToOpenAIBody(request, nil)
	scope := &compactionguard.Scope{}
	calls := 0
	ask := func(rows []map[string]any) (string, error) {
		calls++
		// Simulating what a recursive adapter would do: re-enter the switch
		// inside the summariser turn.
		inner := client.applySwitchesScope(body, nil, &request, nil, scope, nil)
		if msgs, ok := inner["messages"].([]map[string]any); ok && len(msgs) != 16 {
			t.Fatalf("inner turn was compacted: %d messages", len(msgs))
		}
		return "## 目标\n好", nil
	}
	scope.Suppressing(func() {
		_ = client.applySwitchesScope(body, nil, &request, ask, scope, nil)
	})
	if calls != 0 {
		t.Fatalf("suppressed scope called the summariser %d times", calls)
	}
}
