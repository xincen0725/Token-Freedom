// Package compaction ports the legacy providers/compaction.py summary-based
// history compaction: the old span is replaced by a structured handoff note
// written by the model, with the host copying the user's own recent turns and
// the pre-compaction snapshot path into the note verbatim.
package compaction

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/xincen0725/token-freedom/internal/core/ctxtrim"
)

// KeepLast is the verbatim tail size: matches the truncating policy's window
// so switching mechanisms does not change how much recent context the model
// sees.
const KeepLast = 8

// Section is one handoff-note section: key plus the Chinese label the prompt
// and the parser agree on.
type Section struct {
	Key   string
	Label string
}

// Sections are the eight sections, in the order MiniMax documents them.
var Sections = []Section{
	{"goal", "目标"},
	{"constraints", "约束与偏好"},
	{"done", "已完成工作"},
	{"state", "当前状态"},
	{"blockers", "阻塞项"},
	{"decisions", "关键决策"},
	{"pending", "待处理的用户请求"},
	{"context", "核心上下文与已验证命令"},
}

// MaxInputChars is the ceiling on what the summariser is handed.
const MaxInputChars = 120_000

// MaxSummaryChars is the ceiling on the summary accepted back.
const MaxSummaryChars = 8_000

// MaxInputMsgChars is the per-message cap applied before summarising.
const MaxInputMsgChars = 6_000

// Prompt is the handoff-note instruction (legacy PROMPT, verbatim).
const Prompt = `你在为一个长时间运行的编程 Agent 做上下文交接。上面是这次会话的历史。

请把它压缩成一份结构化交接单，供后续轮次继续工作使用。严格按下面八个板块输出，每个板块用 ` + "`## 标题`" + ` 开头，没有内容的板块写「无」。不要写任何开场白或结尾总结。

## 目标
用户最终要达成什么。用一两句话。

## 约束与偏好
用户明确提出的限制、风格要求、技术选型、不许做的事。

## 已完成工作
已经改过哪些文件、跑过哪些命令、验证过什么。列具体路径与命令。

## 当前状态
现在停在哪一步，代码处于什么状态，最近一次操作是什么。

## 阻塞项
还没解决的问题、报错、待确认的疑问。

## 关键决策
做过哪些取舍，为什么这么选。被否决的方案也要写，并标注「不要再试」。

## 待处理的用户请求
用户最近明确提出但还没做完的事，尽量保留用户原话。

## 核心上下文与已验证命令
后续要用到的关键事实：文件路径、接口名、配置项、已确认可用的命令。

要求：
- 只写历史里真实出现过的内容，不要推测、不要补充常识。
- 失败过的尝试要写明「避免重试」及原因。
- 已被用户改口或撤回的要求不要再写进待办。`

// SummaryMarker marks the injected summary; the %d is the original char count.
const SummaryMarker = "…[更早的对话已压缩为下面的交接单，原文 %d 字符]"

// VerbatimUserTurns is how many of the user's own turns are quoted after the
// note.
const VerbatimUserTurns = 3

// VerbatimUserChars is the per-turn ceiling for those quotes.
const VerbatimUserChars = 2_000

// VerbatimTotalChars is the ceiling for the whole quote block.
const VerbatimTotalChars = 3_000

// HostNoteHeading labels the block the host appends. Deliberately not one of
// the eight section labels.
const HostNoteHeading = "## 宿主补齐（以下为原文，未经模型改写）"

// SummaryEnvelopeOpen and Close are the envelope the official clients use for
// injected context (context_trim protects messages carrying this marker).
const (
	SummaryEnvelopeOpen  = `<system-reminder data-role="user-context">`
	SummaryEnvelopeClose = "</system-reminder>"
)

// PrefixReuseMaxShare is the share of MaxInputChars above which the span is
// sent as a rendered transcript instead of its original messages.
const PrefixReuseMaxShare = 1.0

// userTurnCutNote is appended to a quote that had to be cut.
const userTurnCutNote = "\n…[该轮原话较长，已截断；全文见下方快照路径]"

// RoleOf is the role of one row as a plain lowercase string.
func RoleOf(row any, fallback string) string {
	object, ok := row.(map[string]any)
	if !ok {
		return fallback
	}
	raw, present := object["role"]
	if !present || raw == nil {
		return fallback
	}
	text := strings.ToLower(strings.TrimSpace(fmt.Sprintf("%v", raw)))
	if text == "" {
		return fallback
	}
	return text
}

// MessageText is the plain text of one message, flattened for the summariser.
func MessageText(message any) string {
	object, ok := message.(map[string]any)
	if !ok {
		if message == nil {
			return ""
		}
		return fmt.Sprint(message)
	}
	var text string
	switch content := object["content"].(type) {
	case string:
		text = content
	case []any:
		parts := []string{}
		for _, part := range content {
			if block, isObject := part.(map[string]any); isObject {
				for _, field := range []string{"text", "content"} {
					if value, isString := block[field].(string); isString && value != "" {
						parts = append(parts, value)
					}
				}
			} else if value, isString := part.(string); isString {
				parts = append(parts, value)
			}
		}
		text = strings.Join(parts, "\n")
	case nil:
		text = ""
	default:
		text = fmt.Sprint(content)
	}
	calls, _ := object["tool_calls"].([]any)
	if len(calls) > 0 {
		names := []string{}
		for _, raw := range calls {
			call, _ := raw.(map[string]any)
			var function map[string]any
			if call != nil {
				function, _ = call["function"].(map[string]any)
			}
			if function == nil {
				continue
			}
			if name, isString := function["name"].(string); isString && name != "" {
				names = append(names, name)
			}
		}
		if len(names) > 0 {
			text += "\n[调用工具: " + strings.Join(names, ", ") + "]"
		}
	}
	return text
}

// Transcript renders the span as "role: text" lines, newest content
// prioritised: the head (goal, constraints) and the tail (current state) are
// kept, only the middle is dropped when the span is over budget.
func Transcript(messages []any, limit int) string {
	type row struct{ role, text string }
	rows := []row{}
	for _, message := range messages {
		role := RoleOf(message, "user")
		text := MessageText(message)
		if runeLen(text) > MaxInputMsgChars {
			head := MaxInputMsgChars / 2
			tail := MaxInputMsgChars - head
			runes := []rune(text)
			text = string(runes[:head]) + "\n…[中间省略]…\n" + string(runes[len(runes)-tail:])
		}
		if strings.TrimSpace(text) != "" {
			rows = append(rows, row{role, text})
		}
	}
	total := 0
	for _, item := range rows {
		total += runeLen(item.role) + runeLen(item.text) + 3
	}
	join := func(items []row) string {
		lines := make([]string, 0, len(items))
		for _, item := range items {
			lines = append(lines, "["+item.role+"] "+item.text)
		}
		return strings.Join(lines, "\n\n")
	}
	if total <= limit {
		return join(rows)
	}
	headBudget := limit / 3
	tailBudget := limit - headBudget
	head := []row{}
	used := 0
	for _, item := range rows {
		cost := runeLen(item.text) + 8
		if used+cost > headBudget {
			break
		}
		head = append(head, item)
		used += cost
	}
	tail := []row{}
	used = 0
	for index := len(rows) - 1; index >= len(head); index-- {
		cost := runeLen(rows[index].text) + 8
		if used+cost > tailBudget {
			break
		}
		tail = append(tail, rows[index])
		used += cost
	}
	for left, right := 0, len(tail)-1; left < right; left, right = left+1, right-1 {
		tail[left], tail[right] = tail[right], tail[left]
	}
	dropped := len(rows) - len(head) - len(tail)
	body := join(head)
	body += "\n\n…[中间省略 " + strconv.Itoa(dropped) + " 条消息]…\n\n"
	body += join(tail)
	return body
}

// SummaryMessages is the message list for the summariser turn.
//
// Verbatim (preferred) when the span is exactly what would be sent and fits
// the budget: the span's own rows plus the instruction as one more user turn,
// so the upstream prefix cache covers the span. Rendered (fallback) otherwise.
func SummaryMessages(span []any, transcript string) []map[string]any {
	raw := 0
	for _, row := range span {
		raw += runeLen(MessageText(row))
	}
	if float64(raw) <= float64(MaxInputChars)*PrefixReuseMaxShare {
		verbatim := make([]map[string]any, 0, len(span))
		over := false
		for _, row := range span {
			object, ok := row.(map[string]any)
			if !ok {
				verbatim = nil
				break
			}
			if runeLen(MessageText(row)) > MaxInputMsgChars {
				over = true
				break
			}
			verbatim = append(verbatim, object)
		}
		if verbatim != nil && len(verbatim) == len(span) && !over {
			out := make([]map[string]any, 0, len(verbatim)+1)
			out = append(out, verbatim...)
			out = append(out, map[string]any{"role": "user", "content": Prompt})
			return out
		}
	}
	return []map[string]any{{"role": "user", "content": transcript + "\n\n---\n\n" + Prompt}}
}

// SectionNamesFound counts how many of the eight documented sections the
// answer actually has.
func SectionNamesFound(summary string) int {
	found := 0
	for _, section := range Sections {
		pattern := regexp.MustCompile(`(?m)^#{1,3}\s*` + regexp.QuoteMeta(section.Label))
		if pattern.MatchString(summary) {
			found++
		}
	}
	return found
}

// UserTurns is the user's own most recent words, in order, untouched.
func UserTurns(messages []any, limit int) []string {
	if limit <= 0 {
		return []string{}
	}
	picked := []string{}
	spent := 0
	for index := len(messages) - 1; index >= 0; index-- {
		if len(picked) >= limit {
			break
		}
		row := messages[index]
		if RoleOf(row, "") != "user" {
			continue
		}
		text := strings.TrimSpace(MessageText(row))
		if text == "" || ctxtrim.CarriesInstructions(text) {
			continue
		}
		room := VerbatimUserChars
		if remaining := VerbatimTotalChars - spent; remaining < room {
			room = remaining
		}
		if room <= 0 {
			break
		}
		if runeLen(text) > room {
			runes := []rune(text)
			text = strings.TrimRight(string(runes[:room]), " \t\r\n") + userTurnCutNote
		}
		picked = append(picked, text)
		spent += runeLen(text)
	}
	for left, right := 0, len(picked)-1; left < right; left, right = left+1, right-1 {
		picked[left], picked[right] = picked[right], picked[left]
	}
	return picked
}

// withThousands renders 240000 as "240,000".
func withThousands(value int) string {
	digits := strconv.Itoa(value)
	negative := strings.HasPrefix(digits, "-")
	if negative {
		digits = digits[1:]
	}
	out := ""
	for index, r := range digits {
		if index > 0 && (len(digits)-index)%3 == 0 {
			out += ","
		}
		out += string(r)
	}
	if negative {
		return "-" + out
	}
	return out
}

// BuildSummaryMessage wraps the summary in the injected-context envelope,
// appending the host's copies (the user's turns and the snapshot path) when
// present.
func BuildSummaryMessage(summary string, beforeChars int, verbatim []string, snapshot string) map[string]any {
	body := SummaryEnvelopeOpen + "\n" +
		"# 更早的对话（已压缩）\n\n" +
		fmt.Sprintf(SummaryMarker, beforeChars) + "\n\n" +
		strings.TrimSpace(summary)
	if len(verbatim) > 0 || snapshot != "" {
		parts := []string{HostNoteHeading}
		if len(verbatim) > 0 {
			parts = append(parts, "### 用户最近亲手输入的指令（原文，共 "+strconv.Itoa(len(verbatim))+" 条，从早到晚）")
			for index, text := range verbatim {
				parts = append(parts, strconv.Itoa(index+1)+". "+text)
			}
		}
		if snapshot != "" {
			parts = append(parts,
				"### 压缩前的完整历史\n\n"+
					"本次压缩前的全部对话（"+withThousands(beforeChars)+" 字符）已原样存到：\n"+
					"`"+snapshot+"`\n\n"+
					"交接单与原文冲突时以原文为准；需要被省略的细节时读这个文件。")
		}
		body += "\n\n" + strings.Join(parts, "\n\n")
	}
	body += "\n" + SummaryEnvelopeClose
	return map[string]any{"role": "user", "content": body}
}

// SplitProtected splits into (head, summarisable span, verbatim tail).
//
// Two things are never summarised: system/developer rows and instruction
// carriers. The tail never starts inside a tool batch (a tool result must not
// be separated from the call that produced it).
func SplitProtected(messages []any, keepLast int) ([]any, []any, []any) {
	if keepLast < 0 {
		keepLast = 0
	}
	cut := len(messages) - keepLast
	if cut < 0 {
		cut = 0
	}
	for cut > 0 && cut < len(messages) {
		row := messages[cut]
		if _, ok := row.(map[string]any); !ok || RoleOf(row, "") != "tool" {
			break
		}
		cut--
	}
	for cut < len(messages) {
		row := messages[cut]
		role := RoleOf(row, "")
		content := contentOf(row)
		if role == "system" || role == "developer" || ctxtrim.CarriesInstructions(content) {
			cut++
			continue
		}
		break
	}
	span := append([]any(nil), messages[:cut]...)
	tail := append([]any(nil), messages[cut:]...)
	head := []any{}
	for len(span) > 0 {
		row := span[0]
		role := RoleOf(row, "")
		content := contentOf(row)
		if role == "system" || role == "developer" || ctxtrim.CarriesInstructions(content) {
			head = append(head, span[0])
			span = span[1:]
			continue
		}
		break
	}
	return head, span, tail
}

func contentOf(row any) any {
	if object, ok := row.(map[string]any); ok {
		return object["content"]
	}
	return nil
}

// WriteHistorySnapshot saves the full history to disk before compaction
// rewrites it: <dir>/<YYYY-MM-DD>/<sha16>.history.txt. Returns "" when dir is
// empty, the body is blank or the write failed. Never raises.
func WriteHistorySnapshot(rows []any, dir string, day string) string {
	if dir == "" || len(rows) == 0 {
		return ""
	}
	body := renderSnapshot(rows)
	if strings.TrimSpace(body) == "" {
		return ""
	}
	if day == "" {
		day = time.Now().Format("2006-01-02")
	}
	sum := sha256.Sum256([]byte(body))
	path := filepath.Join(dir, day, hex.EncodeToString(sum[:])[:16]+".history.txt")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return ""
	}
	if _, err := os.Stat(path); err == nil {
		return path
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		return ""
	}
	return path
}

// renderSnapshot is one readable block per message for the pre-compaction
// snapshot, with plain [role] headings and the raw content.
func renderSnapshot(rows []any) string {
	blocks := []string{}
	for _, raw := range rows {
		object, ok := raw.(map[string]any)
		if !ok {
			if raw != nil {
				blocks = append(blocks, fmt.Sprint(raw))
			} else {
				blocks = append(blocks, "")
			}
			continue
		}
		role := RoleOf(raw, "")
		if role == "" {
			role = "unknown"
		}
		var content string
		switch typed := object["content"].(type) {
		case []any:
			parts := []string{}
			for _, part := range typed {
				if block, isObject := part.(map[string]any); isObject {
					value := block["text"]
					if value == nil {
						value = block["content"]
					}
					if text, isString := value.(string); isString {
						parts = append(parts, text)
					} else {
						parts = append(parts, "")
					}
				} else if part != nil {
					parts = append(parts, fmt.Sprint(part))
				} else {
					parts = append(parts, "")
				}
			}
			content = strings.Join(parts, "\n")
		case nil:
			content = ""
		case string:
			content = typed
		default:
			content = fmt.Sprint(typed)
		}
		names := []string{}
		if calls, isList := object["tool_calls"].([]any); isList {
			for _, call := range calls {
				entry, _ := call.(map[string]any)
				var function map[string]any
				if entry != nil {
					function, _ = entry["function"].(map[string]any)
				}
				if function == nil {
					continue
				}
				if name, isString := function["name"].(string); isString && name != "" {
					names = append(names, name)
				}
			}
		}
		header := "[" + role + "]"
		if len(names) > 0 {
			header += " [tools: " + strings.Join(names, ", ") + "]"
		}
		blocks = append(blocks, header+"\n"+content)
	}
	return strings.Join(blocks, "\n\n")
}

// SummariseOptions are the per-call knobs for SummariseHistory.
type SummariseOptions struct {
	BudgetTokens  int
	KeepLast      int
	TriggerRatio  float64
	VerbatimTurns int
	SnapshotDir   string
	// Day stamps the snapshot directory ("" reads today).
	Day string
}

// SummariseHistory replaces the old span with a structured summary, keeping
// recent turns. ask performs one real turn and returns the assistant text.
//
// Never raises: on any failure the history is returned unchanged with
// triggered=false and a reason.
func SummariseHistory(messages []any, ask func([]map[string]any) (string, error), opts SummariseOptions) ([]any, map[string]any) {
	items := append([]any(nil), messages...)
	before := ctxtrim.EstimateMessages(rowsAsMaps(items))
	stats := map[string]any{
		"triggered":           false,
		"mode_used":           "off",
		"before_tokens_est":   before,
		"after_tokens_est":    before,
		"saved_tokens_est":    0,
		"scanned":             len(items),
		"summarised_messages": 0,
		"reason":              "",
	}
	if len(items) == 0 {
		return items, stats
	}
	if opts.KeepLast <= 0 {
		opts.KeepLast = KeepLast
	}
	if opts.TriggerRatio <= 0 {
		opts.TriggerRatio = 1.0
	}
	if opts.VerbatimTurns == 0 {
		opts.VerbatimTurns = VerbatimUserTurns
	}
	if float64(before) <= float64(opts.BudgetTokens)*opts.TriggerRatio {
		stats["reason"] = "below_trigger"
		return items, stats
	}

	head, span, tail := SplitProtected(items, opts.KeepLast)
	if len(span) == 0 {
		stats["reason"] = "nothing_summarisable"
		return items, stats
	}
	transcript := Transcript(span, MaxInputChars)
	beforeChars := 0
	for _, row := range span {
		beforeChars += runeLen(MessageText(row))
	}
	if ask == nil {
		stats["reason"] = "ask_failed: no summariser"
		return items, stats
	}
	summary, err := ask(SummaryMessages(span, transcript))
	if err != nil {
		stats["reason"] = "ask_failed: " + err.Error()
		return items, stats
	}
	summary = strings.TrimSpace(summary)
	if summary == "" {
		stats["reason"] = "empty_summary"
		return items, stats
	}
	if runeLen(summary) > MaxSummaryChars {
		runes := []rune(summary)
		summary = strings.TrimRight(string(runes[:MaxSummaryChars]), " \t\r\n") + "\n…[交接单已截断]"
		stats["summary_truncated"] = true
	}
	sections := SectionNamesFound(summary)
	stats["sections_found"] = sections

	quotes := UserTurns(span, opts.VerbatimTurns)
	snapshot := ""
	if opts.SnapshotDir != "" {
		snapshot = WriteHistorySnapshot(items, opts.SnapshotDir, opts.Day)
	}
	stats["verbatim_turns"] = len(quotes)
	if snapshot != "" {
		stats["snapshot"] = snapshot
	}
	replacement := BuildSummaryMessage(summary, beforeChars, quotes, snapshot)
	out := make([]any, 0, len(head)+1+len(tail))
	out = append(out, head...)
	out = append(out, replacement)
	out = append(out, tail...)

	after := ctxtrim.EstimateMessages(rowsAsMaps(out))
	stats["triggered"] = true
	stats["mode_used"] = "summary"
	stats["after_tokens_est"] = after
	stats["saved_tokens_est"] = before - after
	stats["summarised_messages"] = len(span)
	stats["summary_chars"] = runeLen(summary)
	stats["reason"] = "ok"
	if after >= before {
		stats["reason"] = "no_gain"
		stats["triggered"] = false
		stats["mode_used"] = "off"
		stats["after_tokens_est"] = before
		return items, stats
	}
	return out, stats
}

func rowsAsMaps(rows []any) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if object, ok := row.(map[string]any); ok {
			out = append(out, object)
		} else {
			out = append(out, nil)
		}
	}
	return out
}

func runeLen(text string) int { return utf8.RuneCountInString(text) }
