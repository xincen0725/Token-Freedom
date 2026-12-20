package golden

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/minimax"
	"github.com/xincen0725/token-freedom/internal/adapters/orca"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// platform routing mirrors legacy golden.replay():
//
//	workbuddy / qoder / zcode -> replay_sidecar (OpenAI-shaped chunks)
//	minimax                    -> replay_anthropic (Anthropic Messages SSE)
//	orca                       -> replay_orca (envelope fragments assembled)
var replayRoute = map[string]string{
	"workbuddy": "openai",
	"qoder":     "openai",
	"zcode":     "openai",
	"minimax":   "anthropic",
	"orca":      "orca",
}

// The five platforms whose recorded golden pairs existed in the legacy
// repo before this port — the same samples whose 100% replay was legacy
// acceptance criterion #4. vibe/grok/codearts have no recorded sample.
var recordedPlatforms = []string{"workbuddy", "qoder", "zcode", "minimax", "orca"}

// TestRecordedGoldenReplayMatchesTheRecordedSequence is the legacy
// test_golden_replay_matches_event_sequence port: parse the raw stream
// through the production parser and require an exact match to the
// sequence recorded at capture time.
func TestRecordedGoldenReplayMatchesTheRecordedSequence(t *testing.T) {
	for _, platform := range recordedPlatforms {
		pairs := fixturePair(t, platform)
		meta := pairs.meta
		if err := VerifyRaw(pairs.sse, meta); err != nil {
			t.Errorf("%s: %v", platform, err)
			continue
		}
		replayed := Replay(platform, pairs.raw, pairs)
		got := Summarize(replayed)
		want := normRows(meta.Events)
		gotNorm := normRows(got)
		if !reflect.DeepEqual(gotNorm, want) {
			t.Errorf("%s: parser output drifted from the recorded sequence", platform)
			firstDiff(t, platform, gotNorm, want)
		}
	}
}

// TestRecordedGoldenTextAndTerminator is the legacy
// test_golden_text_and_terminator port.
func TestRecordedGoldenTextAndTerminator(t *testing.T) {
	for _, platform := range recordedPlatforms {
		pairs := fixturePair(t, platform)
		rows := Summarize(Replay(platform, pairs.raw, pairs))
		if !strings.Contains(TextOf(rows), "通了") {
			t.Errorf("%s: recorded text lost: %q", platform, TextOf(rows))
		}
		if len(rows) == 0 || rows[len(rows)-1]["type"] != "done" {
			t.Errorf("%s: last event must be done", platform)
		}
		hasUsage := false
		for _, row := range rows {
			if row["type"] == "usage" {
				hasUsage = true
			}
		}
		if !hasUsage {
			t.Errorf("%s: no usage event", platform)
		}
	}
}

// TestRecordedGoldenAggregateMatchRate is the legacy
// test_golden_aggregate_match_rate port: >= 95% contract threshold across
// the recorded set.
func TestRecordedGoldenAggregateMatchRate(t *testing.T) {
	total := 0
	matched := 0
	for _, platform := range recordedPlatforms {
		pairs := fixturePair(t, platform)
		replayed := Summarize(Replay(platform, pairs.raw, pairs))
		expected := pairs.meta.Events
		total += maxOf(len(expected), len(replayed))
		for index := 0; index < len(expected) && index < len(replayed); index++ {
			if reflect.DeepEqual(replayed[index], expected[index]) {
				matched++
			}
		}
	}
	if total == 0 {
		t.Fatal("no recorded events to measure")
	}
	rate := float64(matched) / float64(total)
	if rate < 0.95 {
		t.Errorf("aggregate match rate %.2f%% below 95%%", rate*100)
	}
}

// TestRecordedGoldenContainsNoCredential is the legacy
// test_golden_contains_no_credential port.
func TestRecordedGoldenContainsNoCredential(t *testing.T) {
	for _, platform := range recordedPlatforms {
		raw := fixturePair(t, platform).raw
		lower := strings.ToLower(raw)
		for _, marker := range []string{"bearer ", "authorization", "cloud-ide-jwt"} {
			if strings.Contains(lower, marker) {
				t.Errorf("%s: raw sample contains %q", platform, marker)
			}
		}
	}
}

type pair struct {
	raw  string
	sse  string
	meta Meta
}

func fixturePair(t *testing.T, platform string) pair {
	t.Helper()
	root := goldenRepoRoot(t)
	sse := filepath.Join(root, "fixtures", "golden", platform+"_chat.sse")
	jsonPath := filepath.Join(root, "fixtures", "golden", platform+"_chat.json")
	meta, err := LoadMeta(jsonPath)
	if err != nil {
		t.Skipf("%s: recorded golden pair absent (%v)", platform, err)
	}
	rawBytes := readAll(t, sse)
	return pair{raw: string(rawBytes), sse: sse, meta: meta}
}

// Replay is legacy golden.replay().
func Replay(platform string, raw string, _ pair) []contracts.CanonicalEvent {
	switch replayRoute[platform] {
	case "openai":
		return ReplayOpenAI(raw)
	case "anthropic":
		// legacy replay_anthropic calls events_from_sse without a tools
		// parameter, so the parser mints a fresh index per frame — exactly
		// what minimax.EventsFromSSE does when handed nil.
		return ReplayAnthropic(raw, func(event string, payload map[string]any) []contracts.CanonicalEvent {
			return minimax.EventsFromSSE(event, payload, nil)
		})
	case "orca":
		return ReplayOrca(raw, func(rawText, thinkText string) []contracts.CanonicalEvent {
			return orca.EventsFromStreamText(rawText, thinkText, nil, 0)
		})
	}
	return nil
}

func firstDiff(t *testing.T, platform string, got, want []map[string]any) {
	t.Helper()
	limit := len(got)
	if len(want) < limit {
		limit = len(want)
	}
	for index := 0; index < limit; index++ {
		if !reflect.DeepEqual(got[index], want[index]) {
			t.Errorf("%s first diff at [%d]:\n got: %v\nwant: %v",
				platform, index, got[index], want[index])
			return
		}
	}
	t.Errorf("%s: lengths differ: got %d, want %d", platform, len(got), len(want))
}

// normRows unifies the JSON worlds: recorded rows carry float64 for
// every number, the Go summariser emits ints.
func normRows(rows []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, normMap(row))
	}
	return out
}

func normMap(row map[string]any) map[string]any {
	out := map[string]any{}
	for key, value := range row {
		out[key] = normValue(value)
	}
	return out
}

func normValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return normMap(typed)
	case int:
		return float64(typed)
	case []any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = normValue(item)
		}
		return out
	default:
		return value
	}
}

func maxOf(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func readAll(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := readFileBytes(path)
	if err != nil {
		t.Skipf("sample missing: %v", err)
	}
	return raw
}

func goldenRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := statPath(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found")
		}
		dir = parent
	}
}
