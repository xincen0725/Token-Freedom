package orca_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/orca"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/orca2api"
)

// TestDiffAgainstLegacyOrca replays the frozen legacy outputs
// (fixtures/module5b_expected_orca.json): unpack shapes, render_answer
// de-dup, strip/prose, token estimates, tag filter emissions and the
// events_from_stream_text turns.
func TestDiffAgainstLegacyOrca(t *testing.T) {
	fixture := filepath.Join(orcaRepoRoot(), "fixtures", "module5b_expected_orca.json")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Skipf("local-only fixture absent: %v", err)
	}
	var expected struct {
		Unpacked           map[string]map[string]any `json:"unpacked"`
		RenderedAsk        string                    `json:"rendered_ask"`
		RenderedCompletion string                    `json:"rendered_completion"`
		Strip              map[string]string         `json:"strip"`
		Tokens             map[string]int            `json:"tokens"`
		Filter             map[string]struct {
			Emitted  [][2]any         `json:"emitted"`
			Thinking []string         `json:"thinking"`
			Tools    []map[string]any `json:"tools"`
		} `json:"filter"`
		Turns map[string][]map[string]any `json:"turns"`
	}
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatalf("fixture decode: %v", err)
	}

	// --- unpack battery ---
	unpackCases := map[string]string{
		"bare_ask":            `{"action":"ask","question":"确定开始吗？","options":["开始执行","调整思路","取消"],"thinking":"--"}`,
		"completion_restated": `格式是 {"action":"completion","taskCompletion":"..."}，我算了一下：` + "\n" + `{"action":"completion","taskCompletion":"答案是 42"}`,
		"prose_front":         `pong{"action": "completion", "taskCompletion": "pong"}`,
		"fenced_template":     "示例：\n```json\n{\"action\":\"completion\",\"taskCompletion\":\"...\"}\n```\n{\"action\":\"completion\",\"taskCompletion\":\"真答案\"}",
		"cut_off":             `{"action":"review","ph_1":"--","tool":{"name":"fetch","args":{"url":"h`,
		"plain_prose":         "好的，已经完成。",
		"stacked_review":      `{"action":"review","tool":{"type":"ui","name":"bash","args":{}}}` + "\n执行有一段时间了",
	}
	for name, text := range unpackCases {
		packed := orca2api.Unpack(text)
		got := map[string]any{
			"answer": packed.Answer, "outside": packed.Outside,
			"action": packed.Action, "question": packed.Question,
			"options": packStrings(packed.Options), "thinking": packed.Thinking,
			"tool": packed.Tool, "tail": packed.Tail,
		}
		if !reflect.DeepEqual(normValues(got), normValues(expected.Unpacked[name])) {
			t.Errorf("unpack %s:\n go: %s\npy: %s", name, view(got), view(expected.Unpacked[name]))
		}
	}

	// --- render_answer ---
	plan := "是否按这个思路开始执行？\n1. 拆解\n2. 反汇编"
	asked := orca2api.Unpacked{
		Action: "ask", Outside: plan, Answer: plan,
		Options: []string{"开始执行", "调整思路", "取消"},
	}
	if got := orca2api.RenderAnswer(asked); got != expected.RenderedAsk {
		t.Errorf("rendered_ask:\n go: %q\npy: %q", got, expected.RenderedAsk)
	}
	plain := orca2api.Unpacked{Answer: "完成", Outside: "先说一句", Tail: "补充一句"}
	if got := orca2api.RenderAnswer(plain); got != expected.RenderedCompletion {
		t.Errorf("rendered_completion:\n go: %q\npy: %q", got, expected.RenderedCompletion)
	}

	// --- strip / prose ---
	stripCases := map[string]struct {
		text    string
		actions []string
	}{
		"review_stripped":      {`前面 {"action":"review","tool":{"name":"fetch"}} 后面`, nil},
		"keep_live_completion": {`{"action":"completion","taskCompletion":"第一稿"} 与 {"action":"completion","taskCompletion":"第二稿"}`, nil},
		"prose_before":         {"我准备执行如下操作：\n{\"action\":\"review\",\"tool\":{\"name\":\"bash\"}}", []string{"review"}},
	}
	for name, spec := range stripCases {
		var got string
		if name == "prose_before" {
			got = orca2api.ProseBeforeEnvelopes(spec.text, spec.actions)
		} else {
			got = orca2api.StripEnvelopes(spec.text, spec.actions)
		}
		if got != expected.Strip[name] {
			t.Errorf("strip %s:\n go: %q\npy: %q", name, got, expected.Strip[name])
		}
	}

	// --- token estimates ---
	for name, want := range expected.Tokens {
		var input any
		switch name {
		case "mixed":
			input = "测试mixed text 123"
		case "latin10":
			input = "abcdefghij"
		case "empty":
			input = ""
		}
		if got := orca2api.EstimateTokens(input); got != want {
			t.Errorf("tokens %s: got %d, want %d", name, got, want)
		}
	}

	// --- tag filter ---
	for name, spec := range map[string]string{
		"whole":         `<thinking>思考一下</thinking>好的，回答在此`,
		"split":         `<tool_use>{"name":"Read","input":{"file_path":"/etc/passwd"}}</tool_use>继续`,
		"partial_flush": `<thinking>没写完`,
		"fenced_json":   "```json\n{\"tool\":{\"name\":\"run_shell\",\"args\":{\"command\":\"ls\"}}}\n```",
	} {
		filter := &orca.TagFilter{}
		emitted := [][2]any{}
		for _, pair := range filter.Feed(spec) {
			emitted = append(emitted, [2]any{pair[0], pair[1]})
		}
		for _, pair := range filter.Flush() {
			emitted = append(emitted, [2]any{pair[0], pair[1]})
		}
		want := expected.Filter[name]
		if len(emitted) != len(want.Emitted) {
			t.Errorf("filter %s emissions: got %d, want %d\n go: %s\npy: %s",
				name, len(emitted), len(want.Emitted), view(emitted), view(want.Emitted))
			continue
		}
		for index := range want.Emitted {
			if !reflect.DeepEqual(normValues(emitted[index]), normValues(want.Emitted[index])) {
				t.Errorf("filter %s [%d]:\n go: %s\npy: %s",
					name, index, view(emitted[index]), view(want.Emitted[index]))
			}
		}
		if !reflect.DeepEqual(normValues(filter.Thinking), normValues(want.Thinking)) {
			t.Errorf("filter %s thinking:\n go: %s\npy: %s", name, view(filter.Thinking), view(want.Thinking))
		}
		if !reflect.DeepEqual(normValues(filter.Tools), normValues(want.Tools)) {
			t.Errorf("filter %s tools:\n go: %s\npy: %s", name, view(filter.Tools), view(want.Tools))
		}
	}

	// --- events turns ---
	turnCases := map[string]struct {
		raw, think string
		prompt     int
	}{
		"golden_completion": {`{"action":"completion","taskCompletion":"通了"}`, "", 3},
		"half_estimate":     {"plain text answer", "thinking half", 5},
		"dsml_tool":         {`<｜｜DSML｜DSML｜invoke name="run_shell"><｜｜DSML｜DSML｜parameter name="command">ls</｜｜DSML｜DSML｜parameter></｜｜DSML｜DSML｜invoke>`, "", 0},
	}
	for name, spec := range turnCases {
		events := orca.EventsFromStreamText(spec.raw, spec.think, nil, spec.prompt)
		got := projectTurn(events)
		want := expected.Turns[name]
		compareRows(t, "turn "+name, got, want)
	}
}

func projectTurn(events []contracts.CanonicalEvent) []map[string]any {
	rows := []map[string]any{}
	for _, event := range events {
		row := map[string]any{"type": string(event.Type)}
		row["finish_reason"] = event.FinishReason
		row["delta"] = nil
		if event.Delta != nil {
			row["delta"] = *event.Delta
		}
		row["usage"] = nil
		if event.Usage != nil {
			row["usage"] = map[string]any{
				"input":  event.Usage.InputTokens,
				"output": event.Usage.OutputTokens,
				"source": event.Usage.Source,
			}
		}
		row["tool_call"] = nil
		if event.ToolCall != nil {
			row["tool_call"] = map[string]any{
				"index":           event.ToolCall.Index,
				"name":            deref(event.ToolCall.Name),
				"arguments_delta": event.ToolCall.ArgumentsDelta,
				"id_len":          len(deref(event.ToolCall.ID)),
			}
		}
		row["error"] = nil
		if event.Error != nil {
			row["error"] = event.Error.Code
		}
		rows = append(rows, row)
	}
	return rows
}

func compareRows(t *testing.T, label string, got, want []map[string]any) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s rows: got %d, want %d\n go: %s\npy: %s", label, len(got), len(want), view(got), view(want))
	}
	for index := range want {
		if !reflect.DeepEqual(normValues(got[index]), normValues(want[index])) {
			t.Errorf("%s [%d]:\n go: %s\npy: %s", label, index, view(got[index]), view(want[index]))
		}
	}
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func packStrings(values []string) []any {
	out := make([]any, len(values))
	for index, value := range values {
		out[index] = value
	}
	return out
}

// normValues unifies JSON worlds: nils stay nil (a typed-nil map counts as
// nil), int/int64 become float64, []string and []map become []any.
func normValues(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		if len(typed) == 0 {
			return nil
		}
		out := map[string]any{}
		for key, item := range typed {
			out[key] = normValues(item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = normValues(item)
		}
		return out
	case []string:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = item
		}
		return out
	case []map[string]any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = normValues(item)
		}
		return out
	case [][2]any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = normValues(item)
		}
		return out
	case [2]any:
		return []any{typed[0], typed[1]}
	case nil:
		return nil
	case string:
		if typed == "" {
			return nil
		}
		return typed
	case int:
		return float64(typed)
	case int64:
		return float64(typed)
	case float64:
		return typed
	}
	return value
}

func view(value any) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

func orcaRepoRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		return "."
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "."
		}
		dir = parent
	}
}
