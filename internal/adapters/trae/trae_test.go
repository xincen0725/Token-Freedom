package trae_test

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/xincen0725/token-freedom/internal/adapters/trae"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

func TestIsPaidVariant(t *testing.T) {
	if !trae.IsPaidVariant("kimi-k3__max") {
		t.Error("max must be paid")
	}
	if trae.IsPaidVariant("kimi-k3__dev") {
		t.Error("dev must not be paid")
	}
	if trae.IsPaidVariant("kimi-k3") {
		t.Error("plain must not be paid")
	}
}

func TestDeviceIdentity(t *testing.T) {
	deviceID, machineID := trae.DeviceIdentity("some-uid")
	if len(deviceID) != 19 || len(machineID) != 64 {
		t.Errorf("identity = %s %s", deviceID, machineID)
	}
	// Deterministic per uid, differs per uid.
	d2, m2 := trae.DeviceIdentity("some-uid")
	if d2 != deviceID || m2 != machineID {
		t.Error("not stable")
	}
	d3, _ := trae.DeviceIdentity("other-uid")
	if d3 == deviceID {
		t.Error("accounts must not share device ids")
	}
}

func TestLegacyUIDKeepsCapturedConstants(t *testing.T) {
	deviceID, machineID := trae.DeviceIdentity(trae.LegacyUID)
	if deviceID != trae.DeviceID || machineID != trae.MachineID {
		t.Error("legacy uid must map to the captured constants verbatim")
	}
}

func TestDeriveKeyPinLength(t *testing.T) {
	if _, err := trae.DeriveKey([]byte("short")); err == nil {
		t.Error("pin must be 8 bytes")
	}
	key, err := trae.DeriveKey([]byte("12345678"))
	if err != nil || len(key) != 32 {
		t.Errorf("key = %d bytes, err = %v", len(key), err)
	}
}

func TestEncrypt(t *testing.T) {
	plaintext := []byte(`{"test":true}`)
	ts := int64(1700000000)
	pin, _ := base64.StdEncoding.DecodeString("MTIzNDU2Nzg=")
	body, pinHex, requestedAt, err := trae.Encrypt(plaintext, &ts, pin)
	if err != nil || requestedAt != "1700000000" {
		t.Fatalf("encrypt = %v %v %v", body, requestedAt, err)
	}
	raw, err := base64.StdEncoding.DecodeString(body)
	if err != nil || len(raw) < 12+16 {
		t.Fatalf("body decode: %d bytes", len(raw))
	}
	_ = pinHex
}

func TestBuildHeaders(t *testing.T) {
	headers := trae.BuildHeaders("token", "0102030405060708", "1700000000", "", "")
	if headers["Authorization"] != "Cloud-IDE-JWT token" {
		t.Errorf("auth = %q", headers["Authorization"])
	}
	if headers["x-request-pin"] != "0102030405060708" {
		t.Errorf("pin = %q", headers["x-request-pin"])
	}
	if !strings.HasPrefix(headers["traceparent"], "00-") {
		t.Errorf("traceparent = %q", headers["traceparent"])
	}
	if headers["referer"] != "https://coresg-normal.trae.ai"+trae.TaskPath {
		t.Errorf("referer = %q", headers["referer"])
	}
}

func TestImageNoteShapes(t *testing.T) {
	if got := trae.ImageNote("not://a-url", false); !strings.Contains(got, "格式未知") {
		t.Errorf("unknown = %q", got)
	}
	note := trae.ImageNote("https://x.example/pic.png", false)
	if !strings.Contains(note, "远程地址") || !strings.Contains(note, "上传失败") {
		t.Errorf("remote = %q", note)
	}
	uploaded := trae.ImageNote("https://x.example/pic.png", true)
	if !strings.Contains(uploaded, "已上传") {
		t.Errorf("uploaded = %q", uploaded)
	}
}

func TestCapBlock(t *testing.T) {
	text := strings.Repeat("a", 200)
	capped := trae.CapBlock(text, 100)
	if utf8.RuneCountInString(capped) > 100 || !strings.Contains(capped, "已压缩") {
		t.Errorf("capped len = %d", utf8.RuneCountInString(capped))
	}
	if got := trae.CapBlock("short", 100); got != "short" {
		t.Errorf("short pass-through = %q", got)
	}
}

func strPtr(s string) *string { return &s }

func TestFlattenMessagesLoneUserPassesThrough(t *testing.T) {
	out := trae.FlattenMessages([]contracts.Message{
		{Role: contracts.RoleUser, Content: strPtr("hi")},
	}, nil, false)
	if out != "hi" {
		t.Errorf("out = %q", out)
	}
}

func TestFlattenMessagesRolesAndToolLabels(t *testing.T) {
	out := trae.FlattenMessages([]contracts.Message{
		{Role: contracts.RoleSystem, Content: strPtr("be terse")},
		{Role: contracts.RoleUser, Content: strPtr("first")},
		{Role: contracts.RoleAssistant, Content: strPtr("reply"),
			ToolCalls: []contracts.ToolCall{{ID: "call-1", Function: contracts.FunctionCall{Name: "lookup", Arguments: `{"q":"x"}`}}}},
		{Role: contracts.RoleTool, Content: strPtr("answer"), ToolCallID: "call-1"},
		{Role: contracts.RoleUser, Content: strPtr("second")},
	}, nil, false)
	for _, want := range []string{"[system]", "[user]", "[assistant]", "[tool result: lookup]", "[tool_calls]"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestToolCallCollectorAccumulatesFragments(t *testing.T) {
	collector := trae.NewCollector(nil)
	collector.Feed(map[string]any{
		"toolcall_id": "call-1", "tool_name": "WebFetch", "require_local_execution": true,
		"arguments": `{"url":"http"}`,
	})
	collector.Feed(map[string]any{
		"toolcall_id": "call-1", "tool_name": "WebFetch", "require_local_execution": true,
		"arguments": `{"url":"s://"}`,
	})
	collector.Feed(map[string]any{
		"toolcall_id": "call-2", "tool_name": "Bash", "require_local_execution": false,
		"arguments": `{"command":"ls"}`,
	})
	if collector.Len() != 1 {
		t.Fatalf("calls = %d", collector.Len())
	}
	events := collector.Events()
	encoded := events[0].ToolCall.ArgumentsDelta
	var args map[string]string
	json.Unmarshal([]byte(encoded), &args)
	if args["url"] != "https://" {
		t.Errorf("args = %v", args)
	}
	if events[0].ToolCall.Name == nil || *events[0].ToolCall.Name != "WebFetch" {
		t.Errorf("name = %v", events[0].ToolCall.Name)
	}
}

func TestQueueFrame(t *testing.T) {
	position, queueID := trae.QueueFrame(`{"data":{"position":3,"queue_id":"q-9"}}`)
	if position != 3 || queueID != "q-9" {
		t.Errorf("queue = %d %q", position, queueID)
	}
	if position, _ := trae.QueueFrame(`not json`); position != 0 {
		t.Errorf("garbage = %d", position)
	}
}

func TestQueryParts(t *testing.T) {
	raw, _ := json.Marshal(trae.QueryParts("hi", []string{"img-1"}))
	text := string(raw)
	if !strings.Contains(text, `"content":"hi"`) || !strings.Contains(text, `"image_id":"img-1"`) {
		t.Errorf("parts = %s", text)
	}
}

func TestUsageFromEvent(t *testing.T) {
	usage := trae.UsageFromEvent(map[string]any{
		"usage": map[string]any{
			"prompt_tokens":               100.0,
			"completion_tokens":           50.0,
			"cache_read_input_tokens":     20.0,
			"cache_creation_input_tokens": 5.0,
			"reasoning_tokens":            30.0,
			"cluster":                     "normal_context",
			"credits":                     1.25,
		},
	})
	if usage == nil {
		t.Fatal("usage must parse")
	}
	if usage.InputTokens != 100 || usage.OutputTokens != 50 {
		t.Errorf("usage = %+v", usage)
	}
	if usage.CachedTokens != 20 || usage.CacheWriteTokens != 5 {
		t.Errorf("cache = %d/%d", usage.CachedTokens, usage.CacheWriteTokens)
	}
	if usage.ReasoningTokens != 30 || usage.UsageCluster != "normal_context" {
		t.Errorf("reasoning/cluster = %d/%s", usage.ReasoningTokens, usage.UsageCluster)
	}
	if usage.Credits == nil || *usage.Credits != 1.25 {
		t.Errorf("credits = %v", usage.Credits)
	}
}

func TestHistoryAnswer(t *testing.T) {
	inner := `{"raw_messages":[{"role":"user","content":[{"type":"text","text":"q"}]},{"role":"assistant","content":[{"type":"text","text":"final answer"}]}]}`
	payload, _ := json.Marshal(map[string]any{"history_data": map[string]any{"messages": inner}})
	if got := trae.HistoryAnswer(string(payload)); got != "final answer" {
		t.Errorf("answer = %q", got)
	}
	if got := trae.HistoryAnswer("not json"); got != "" {
		t.Errorf("garbage = %q", got)
	}
}

func TestEventsFromSSE(t *testing.T) {
	// thought event with reasoning_content and thought.
	events := trae.EventsFromSSE("thought", `{"reasoning_content":"thinking...","thought":"actual"}`)
	if len(events) != 2 {
		t.Fatalf("thought events = %d", len(events))
	}
	if events[0].Type != contracts.EventTypeReasoningDelta || events[1].Type != contracts.EventTypeTextDelta {
		t.Errorf("types = %v %v", events[0].Type, events[1].Type)
	}
	// code 1005 error.
	errors := trae.EventsFromSSE("error", `{"code":"1005","msg":"nope"}`)
	if len(errors) != 1 || errors[0].Error.Code != "model_not_entitled" {
		t.Errorf("1005 = %+v", errors)
	}
	// generic error.
	errors = trae.EventsFromSSE("error", `{"code":"999"}`)
	if len(errors) != 1 || errors[0].Error.Code != "upstream_error" {
		t.Errorf("generic = %+v", errors)
	}
}

func TestTruthyFlag(t *testing.T) {
	if !trae.TruthyFlag("1") || !trae.TruthyFlag("true") || !trae.TruthyFlag(true) {
		t.Error("truthy forms must pass")
	}
	if trae.TruthyFlag("0") || trae.TruthyFlag(false) || trae.TruthyFlag("no") {
		t.Error("falsy forms must fail")
	}
}

func TestAccountExpiryAndDeviceIDs(t *testing.T) {
	account := &trae.Account{UID: "u", ExpiresAt: 1700000000, Enabled: true}
	if !account.Expired() {
		t.Error("past expiry must be expired")
	}
	fresh := &trae.Account{UID: "u"}
	if fresh.Expired() {
		t.Error("zero expiry must not be expired")
	}
	captured := &trae.Account{UID: "u", DeviceID: "d1", MachineID: "m1"}
	d, m := captured.DeviceIDs()
	if d != "d1" || m != "m1" {
		t.Errorf("captured must win: %s %s", d, m)
	}
}
