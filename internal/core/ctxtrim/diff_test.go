// Package ctxtrim_test replays the legacy context_trim.py reference set
// (`fixtures/module7_expected_ctxtrim.json`, local-only).
package ctxtrim_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/ctxtrim"
)

func TestDiffAgainstLegacyCtxtrim(t *testing.T) {
	fixture := filepath.Join(repoRoot(), "fixtures", "module7_expected_ctxtrim.json")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Skipf("local-only fixture absent: %v", err)
	}
	var payload struct {
		EstimateText []struct {
			Input  string `json:"input"`
			Output int    `json:"output"`
		} `json:"estimate_text"`
		EstimateMessages []struct {
			Input  []map[string]any `json:"input"`
			Output int              `json:"output"`
		} `json:"estimate_messages"`
		Cap []struct {
			Input struct {
				Text string `json:"text"`
				Max  int    `json:"max"`
			} `json:"input"`
			Output  string `json:"output"`
			Changed bool   `json:"changed"`
		} `json:"cap"`
		Compress []struct {
			Input struct {
				Messages     []any   `json:"messages"`
				BudgetTokens int     `json:"budget_tokens"`
				KeepLast     int     `json:"keep_last"`
				PerMsgChars  int     `json:"per_msg_chars"`
				TriggerRatio float64 `json:"trigger_ratio"`
			} `json:"input"`
			Output []map[string]any `json:"output"`
			Stats  map[string]any   `json:"stats"`
		} `json:"compress"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("fixture decode: %v", err)
	}

	for index, c := range payload.EstimateText {
		if got := ctxtrim.EstimateText(c.Input); got != c.Output {
			t.Errorf("EstimateText[%d](%q) = %d, legacy %d", index, c.Input, got, c.Output)
		}
	}
	for index, c := range payload.EstimateMessages {
		if got := ctxtrim.EstimateMessages(c.Input); got != c.Output {
			t.Errorf("EstimateMessages[%d] = %d, legacy %d", index, got, c.Output)
		}
	}
	for index, c := range payload.Cap {
		got, changed := ctxtrim.CapText(c.Input.Text, c.Input.Max)
		if got != c.Output || changed != c.Changed {
			t.Errorf("CapText[%d] = (%q,%v), legacy (%q,%v)", index, got, changed, c.Output, c.Changed)
		}
	}
	for index, c := range payload.Compress {
		got, stats := ctxtrim.CompressHistory(
			normalizeRows(c.Input.Messages), c.Input.BudgetTokens,
			c.Input.KeepLast, c.Input.PerMsgChars, c.Input.TriggerRatio)
		if !jsonEqual(got, c.Output) {
			t.Errorf("Compress[%d] rows differ:\n go: %s\npython: %s",
				index, mustJSON(got), mustJSON(c.Output))
		}
		for _, key := range []string{"triggered", "mode_used", "before_tokens_est", "after_tokens_est", "saved_tokens_est", "compressed_blocks", "budget_met", "per_msg_chars_used"} {
			wantValue, wantThere := c.Stats[key]
			gotValue, gotThere := stats[key]
			if wantThere != gotThere || !reflect.DeepEqual(toJSONShape(gotValue), toJSONShape(wantValue)) {
				t.Errorf("Compress[%d].%s: go=%v python=%v", index, key, gotValue, wantValue)
			}
		}
	}
}

func normalizeRows(rows []any) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		item, _ := row.(map[string]any)
		out = append(out, item)
	}
	return out
}

func jsonEqual(got, want any) bool {
	return reflect.DeepEqual(toJSONShape(got), toJSONShape(want))
}

func toJSONShape(value any) any {
	switch typed := value.(type) {
	case int:
		// JSON numbers decode as float64; the Go stats carry ints.
		return float64(typed)
	case int64:
		return float64(typed)
	case []map[string]any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = toJSONShape(item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = toJSONShape(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = toJSONShape(item)
		}
		return out
	}
	return value
}

func mustJSON(value any) string {
	raw, _ := json.Marshal(value)
	return string(raw)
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
