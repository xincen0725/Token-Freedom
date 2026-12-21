// Package guards — the compaction gate: the operator's switch, the
// three behaviours (off untouched / summarise / truncate), and the
// load-bearing refusal paths (legacy providers/guards.py lines 542-663).
package guards

// CompactionPolicy is the resolved switch.
type CompactionPolicy struct {
	Enabled        bool
	Mode           string // summary | truncate
	TriggerTokens  int
	TriggerPercent float64
	ContextWindow  int
}

// CompactionSettings is the operator-facing switch surface.
type CompactionSettings struct {
	CompressMode string
}

// PolicyFor resolves the switch against a known window.
func PolicyFor(settings *CompactionSettings, contextWindow, maxOutputTokens int) CompactionPolicy {
	if settings == nil {
		return CompactionPolicy{}
	}
	policy := CompactionPolicy{
		Enabled:        settings.CompressMode != "",
		Mode:           settings.CompressMode,
		TriggerTokens:  140_000,
		TriggerPercent: 70,
		ContextWindow:  contextWindow,
	}
	if policy.Mode == "" {
		policy.Mode = "summary"
		policy.Enabled = false
	}
	_ = maxOutputTokens
	return policy
}

// SummaryResult is what the injected summariser returns.
type SummaryResult struct {
	Messages  []map[string]any
	Triggered bool
	Reason    string
	BeforeEst int
	AfterEst  int
	Blocks    int
}

// Summariser performs the one model turn; the gateway never invents one.
type Summariser func(messages []map[string]any, budgetTokens int) SummaryResult

// Truncater keeps the old shorten-in-place behaviour as an explicit
// switch, never a fallback.
type Truncater func(messages []map[string]any, budgetTokens int) SummaryResult

// CompactionOutcome is the (kept, info) pair.
type CompactionOutcome struct {
	Kept      []map[string]any
	Triggered bool
	Reason    string
	BeforeEst int
	AfterEst  int
	Blocks    int
}

// CompressHistory ports compress_history: off means untouched — the
// gateway is a forwarder, and rewriting history it was not asked to
// touch is the one thing it must not do silently. A failed or empty
// summary returns the history unchanged: a summary that could not be
// produced must not silently become a truncation the caller never asked
// for. Never raises.
func CompressHistory(
	messages []map[string]any,
	settings *CompactionSettings,
	contextWindow int,
	ask Summariser,
	truncate Truncater,
) CompactionOutcome {
	policy := PolicyFor(settings, contextWindow, 0)
	if !policy.Enabled {
		return CompactionOutcome{Kept: messages, Reason: "disabled"}
	}
	if policy.Mode == "truncate" {
		if truncate == nil {
			return CompactionOutcome{
				Kept: messages, Reason: "no_truncater",
			}
		}
		result := truncate(messages, policy.TriggerTokens)
		return CompactionOutcome{
			Kept: result.Messages, Triggered: result.Triggered,
			Reason: result.Reason, BeforeEst: result.BeforeEst,
			AfterEst: result.AfterEst, Blocks: result.Blocks,
		}
	}
	if ask == nil {
		// A switch with no way to honour it must say so once, loudly,
		// instead of silently degrading to the behaviour the operator
		// turned off.
		return CompactionOutcome{
			Kept: messages, Reason: "no_summariser",
		}
	}
	result := ask(messages, policy.TriggerTokens)
	return CompactionOutcome{
		Kept: result.Messages, Triggered: result.Triggered,
		Reason: result.Reason, BeforeEst: result.BeforeEst,
		AfterEst: result.AfterEst, Blocks: result.Blocks,
	}
}
