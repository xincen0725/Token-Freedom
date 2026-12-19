package render_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/render"
)

var (
	// idRE matches a quoted id token with its optional prefix (uuid4 hex,
	// possibly prefixed chatcmpl-/msg_/resp_/fc_/toolu_). Replacement keeps
	// JSON validity so canonicalJSON can re-parse afterwards.
	idRE      = regexp.MustCompile(`"(?:chatcmpl-|msg_|resp_|fc_|toolu_)?[0-9a-f]{32}"`)
	createdRE = regexp.MustCompile(`"created":\d+|"created_at":\d+`)
)

// diffAgainstLegacy replays the kiro golden event list through the Go
// renderers and compares each frame against the legacy gateway's output
// (fixtures/module1_expected_frames.json, generated from legacy render.py).
// Random ids/created timestamps are normalised on both sides first; the
// fixture lives outside the repo, so the test skips where it is absent.
func TestGoldenDiffAgainstLegacyRenderers(t *testing.T) {
	fixture := findRepoRoot() + "/fixtures/module1_expected_frames.json"
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Skipf("legacy frame fixture not present (local-only): %v", err)
	}
	var expected map[string][]string
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatalf("fixture decode: %v", err)
	}

	events := kiroGoldenEvents()

	got := map[string][]string{
		"chat":      render.RenderChatStream(events, "kiro/qwen3-coder-next"),
		"messages":  render.RenderMessagesStream(events, "kiro/qwen3-coder-next"),
		"responses": render.RenderResponsesStream(events, "kiro/qwen3-coder-next"),
	}

	for name := range expected {
		if len(expected[name]) != len(got[name]) {
			t.Errorf("%s frame count: legacy=%d go=%d", name, len(expected[name]), len(got[name]))
			continue
		}
		for i := range expected[name] {
			legacy := normalizeFrame(expected[name][i])
			goFrame := normalizeFrame(got[name][i])
			if legacy != goFrame {
				t.Errorf("%s frame %d differs:\n legacy: %s\n    go: %s", name, i, legacy, goFrame)
			}
		}
	}
}

// normalizeFrame strips the volatile identity fields (uuid ids, created
// timestamps); with canonicalJSON re-serialises the JSON payload in a
// sorted-key form, so the diff is semantic (JSON object equality), not byte
// equality — field order is not part of the frozen contract.
func normalizeFrame(frame string) string {
	// event-prefixed frames first: strip ids/created inside the data payload.
	if strings.HasPrefix(frame, "event: ") {
		parts := strings.SplitN(frame, "data: ", 2)
		if len(parts) == 2 {
			payload := parts[1]
			payload = createdRE.ReplaceAllString(idRE.ReplaceAllString(payload, `"~id~"`), `"created":0`)
			return parts[0] + "data: " + canonicalJSON(payload) + "\n\n"
		}
		return frame
	}
	if strings.HasPrefix(frame, "data: ") {
		payload := strings.TrimSuffix(strings.TrimPrefix(frame, "data: "), "\n\n")
		if payload != "[DONE]" {
			payload = createdRE.ReplaceAllString(idRE.ReplaceAllString(payload, `"~id~"`), `"created":0`)
			return "data: " + canonicalJSON(payload) + "\n\n"
		}
	}
	return frame
}

func canonicalJSON(payload string) string {
	var v any
	if err := json.Unmarshal([]byte(payload), &v); err != nil {
		return payload
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return payload
	}
	return string(raw)
}

// kiroGoldenEvents rebuilds the canonical event list from the local kiro
// golden sample (text "通了" + estimated usage + stop). The usage event
// carries no payload, exactly like the legacy fixture generator: legacy
// render.py treats a payload-less USAGE as "no usage seen".
func kiroGoldenEvents() []contracts.CanonicalEvent {
	delta := "通了"
	return []contracts.CanonicalEvent{
		{Type: contracts.EventTypeTextDelta, Delta: &delta},
		{Type: contracts.EventTypeUsage, Usage: nil},
		{Type: contracts.EventTypeDone, FinishReason: "stop"},
	}
}

func findRepoRoot() string {
	wd, err := os.Getwd()
	if err != nil {
		return "."
	}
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
