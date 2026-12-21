package guards_test

import (
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/guards"
)

func messages(count int) []map[string]any {
	out := []map[string]any{}
	for index := 0; index < count; index++ {
		out = append(out, map[string]any{"role": "user", "content": "x"})
	}
	return out
}

// Legacy: off means untouched. The gateway is a forwarder, and
// rewriting history it was not asked to touch is the one thing it must
// not do silently.
func TestCompactionOffMeansUntouched(t *testing.T) {
	history := messages(5)
	outcome := guards.CompressHistory(history, nil, 0, nil, nil)
	if outcome.Triggered || outcome.Reason != "disabled" {
		t.Errorf("off: %+v", outcome)
	}
	if len(outcome.Kept) != len(history) {
		t.Error("off must keep every message")
	}
}

// A switch with no summariser must say so, not silently truncate.
func TestNoSummariserSaysSo(t *testing.T) {
	history := messages(5)
	outcome := guards.CompressHistory(history, &guards.CompactionSettings{
		CompressMode: "summary",
	}, 200_000, nil, nil)
	if outcome.Triggered || outcome.Reason != "no_summariser" {
		t.Errorf("no summariser: %+v", outcome)
	}
	if len(outcome.Kept) != len(history) {
		t.Error("history sent unchanged")
	}
}

// A failed summary sends the history unchanged — the operator's choice:
// a summary that could not be produced must not become a truncation the
// caller never asked for.
func TestFailedSummarySendsUnchanged(t *testing.T) {
	history := messages(5)
	ask := func(messages []map[string]any, budgetTokens int) guards.SummaryResult {
		return guards.SummaryResult{Messages: history, Reason: "summary_failed"}
	}
	outcome := guards.CompressHistory(history, &guards.CompactionSettings{
		CompressMode: "summary",
	}, 200_000, ask, nil)
	if outcome.Triggered {
		t.Error("a failed summary must not read as triggered")
	}
	if len(outcome.Kept) != len(history) {
		t.Error("a failed summary keeps the history unchanged")
	}
}

// A working summary replaces the old span.
func TestWorkingSummaryCompresses(t *testing.T) {
	history := messages(20)
	ask := func(messages []map[string]any, budgetTokens int) guards.SummaryResult {
		return guards.SummaryResult{
			Messages:  append([]map[string]any{{"role": "assistant", "content": "handoff"}}, messages[len(messages)-2:]...),
			Triggered: true, Reason: "ok", BeforeEst: 4000, AfterEst: 600,
		}
	}
	outcome := guards.CompressHistory(history, &guards.CompactionSettings{
		CompressMode: "summary",
	}, 200_000, ask, nil)
	if !outcome.Triggered {
		t.Fatal("must trigger")
	}
	if len(outcome.Kept) != 3 {
		t.Errorf("kept: %d", len(outcome.Kept))
	}
}

// Truncate mode is an explicit opt-out, never a fallback: it runs only
// when the operator chose it.
func TestTruncateModeIsExplicit(t *testing.T) {
	history := messages(20)
	truncate := func(messages []map[string]any, budgetTokens int) guards.SummaryResult {
		return guards.SummaryResult{
			Messages: messages[:2], Triggered: true, Reason: "ok", Blocks: 18,
		}
	}
	outcome := guards.CompressHistory(history, &guards.CompactionSettings{
		CompressMode: "truncate",
	}, 200_000, nil, truncate)
	if !outcome.Triggered || outcome.Blocks != 18 || len(outcome.Kept) != 2 {
		t.Errorf("truncate: %+v", outcome)
	}
}
