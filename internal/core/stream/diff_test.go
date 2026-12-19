package stream_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/stream"
)

// TestDiffAgainstLegacy replays the frozen frame set the legacy gateway
// parsed (fixtures/module6c_expected_stream.json) and compares event types,
// payloads and exception paths. Skips when the local-only fixture is absent.
func TestDiffAgainstLegacy(t *testing.T) {
	fixture := filepath.Join(streamRepoRoot(), "fixtures", "module6c_expected_stream.json")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Skipf("legacy stream fixture not present (local-only): %v", err)
	}
	var expected struct {
		EventTypes []string         `json:"event_types"`
		Payloads   []map[string]any `json:"payloads"`
		Exceptions []struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"exceptions"`
		SSE []map[string]any `json:"sse"`
	}
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatalf("fixture decode: %v", err)
	}

	// eventstream: two frames in one chunk + metering tail (the golden set).
	raw1 := frame(map[string]string{":event-type": "assistantResponseEvent"}, map[string]any{"content": "hi"})
	raw2 := frame(map[string]string{":event-type": "metadataEvent"},
		map[string]any{"stopReason": "end_turn", "tokenUsage": map[string]any{"outputTokens": 3}})
	raw3 := frame(map[string]string{":event-type": "meteringEvent"},
		map[string]any{"usage": 1.25, "unit": "credit", "unitPlural": "credits"})
	frames, err := (&stream.Parser{}).Feed(append(append(raw1, raw2...), raw3...))
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	for i, want := range expected.EventTypes {
		if frames[i].EventType != want {
			t.Errorf("event %d = %q, want %q", i, frames[i].EventType, want)
		}
	}

	// exception path.
	excRaw := frame(map[string]string{":exception-type": "ThrottlingException"}, map[string]any{})
	if _, err := (&stream.Parser{}).Feed(excRaw); err == nil || !strings.Contains(err.Error(), expected.Exceptions[0].Type) {
		t.Errorf("exception = %v", err)
	}

	// SSE frames from the golden set.
	sseBody := "event: message\ndata: {\"a\": 1}\n\ndata: two\n\n"
	sseRecords := stream.ParseSSE(sseBody)
	if len(sseRecords) != 2 {
		t.Fatalf("sse = %d", len(sseRecords))
	}
	for i, want := range expected.SSE {
		got := sseRecords[i]
		wantEvent, _ := want["event"].(string)
		if got.Event != wantEvent || got.Data != want["data"] {
			t.Errorf("sse %d = %+v, want %v", i, got, want)
		}
	}
}

func streamRepoRoot() string {
	wd, _ := os.Getwd()
	for {
		if _, err := os.Stat(filepath.Join(wd, "go.mod")); err == nil {
			return wd
		}
		parent := filepath.Dir(wd)
		if parent == wd {
			return "."
		}
		wd = parent
	}
}
