// Package sidecar_test replays the legacy to_openai_body reference set
// (`fixtures/module7_expected_openai_body.json`, local-only).
package sidecar_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/sidecar"
)

func TestDiffToOpenAIBodyAgainstLegacy(t *testing.T) {
	fixture := filepath.Join(repoRoot(), "fixtures", "module7_expected_openai_body.json")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Skipf("local-only fixture absent: %v", err)
	}
	var cases []struct {
		Name    string `json:"name"`
		Request struct {
			Model             string           `json:"model"`
			Thinking          string           `json:"thinking"`
			MaxTokens         *int             `json:"max_tokens"`
			Temperature       *float64         `json:"temperature"`
			TopP              *float64         `json:"top_p"`
			Stop              []string         `json:"stop"`
			ResponseFormat    map[string]any   `json:"response_format"`
			ParallelToolCalls *bool            `json:"parallel_tool_calls"`
			ToolChoice        any              `json:"tool_choice"`
			Messages          []map[string]any `json:"messages"`
			Tools             []map[string]any `json:"tools"`
		} `json:"request"`
		SpecLadder [][2]string    `json:"spec_ladder"`
		Output     map[string]any `json:"output"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("fixture decode: %v", err)
	}
	for index, c := range cases {
		request := contracts.CanonicalRequest{
			Model:     c.Request.Model,
			Thinking:  contracts.ThinkingLevel(c.Request.Thinking),
			MaxTokens: 0,
			Stop:      c.Request.Stop,
		}
		if c.Request.MaxTokens != nil {
			request.MaxTokens = *c.Request.MaxTokens
		}
		request.Temperature = c.Request.Temperature
		request.TopP = c.Request.TopP
		request.ResponseFormat = c.Request.ResponseFormat
		request.ParallelToolCalls = c.Request.ParallelToolCalls
		request.ToolChoice = c.Request.ToolChoice
		request.Messages = make([]contracts.Message, 0, len(c.Request.Messages))
		for _, row := range c.Request.Messages {
			message := contracts.Message{Role: contracts.Role(strOf(row["role"]))}
			if content, ok := row["content"].(string); ok {
				value := content
				message.Content = &value
			}
			if name, ok := row["name"].(string); ok {
				message.Name = name
			}
			if id, ok := row["tool_call_id"].(string); ok {
				message.ToolCallID = id
			}
			for _, rawCall := range listOf(row["tool_calls"]) {
				function, _ := rawCall["function"].(map[string]any)
				call := contracts.ToolCall{ID: strOf(rawCall["id"]), Type: "function"}
				if function != nil {
					call.Function.Name = strOf(function["name"])
					call.Function.Arguments = strOf(function["arguments"])
				}
				message.ToolCalls = append(message.ToolCalls, call)
			}
			request.Messages = append(request.Messages, message)
		}
		request.Tools = make([]contracts.ToolDefinition, 0, len(c.Request.Tools))
		for _, rawTool := range c.Request.Tools {
			function, _ := rawTool["function"].(map[string]any)
			tool := contracts.ToolDefinition{Type: strOf(rawTool["type"])}
			if function != nil {
				tool.Function.Name = strOf(function["name"])
				tool.Function.Description = strOf(function["description"])
				if parameters, ok := function["parameters"].(map[string]any); ok {
					tool.Function.Parameters = parameters
				}
			}
			request.Tools = append(request.Tools, tool)
		}
		var spec *sidecar.ModelSpec
		if c.SpecLadder != nil {
			spec = &sidecar.ModelSpec{ID: c.Request.Model, ReasoningPairs: c.SpecLadder}
		}
		_ = spec

		got := sidecar.ToOpenAIBody(request, spec)
		if canonical(got) != canonical(c.Output) {
			t.Errorf("case %d %q differs:\n go: %s\npython: %s",
				index, c.Name, canonical(got), canonical(c.Output))
		}
	}
}

// canonical serialises a JSON tree with sorted map keys so both sides
// compare byte-for-byte whatever their in-memory numeric types were.
func canonical(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		return "<unmarshalable>"
	}
	return string(raw)
}

func strOf(value any) string {
	text, _ := value.(string)
	return text
}

func listOf(value any) []map[string]any {
	raw, _ := value.([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if entry, ok := item.(map[string]any); ok {
			out = append(out, entry)
		}
	}
	return out
}

func repoRoot() string {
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
