// Package inject ports legacy core/inject.py verbatim: operator prompt blocks.
package inject

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// Slot names and order (legacy SLOTS).
const (
	SlotPrefix     = "prefix"
	SlotSuffix     = "suffix"
	SlotBeforeUser = "before_user"
	SlotAfterUser  = "after_user"
)

var Slots = []string{SlotPrefix, SlotSuffix, SlotBeforeUser, SlotAfterUser}

// SlotLabels mirrors legacy SLOT_LABELS.
var SlotLabels = map[string]string{
	SlotPrefix:     "客户端提示词之前",
	SlotSuffix:     "客户端提示词之后",
	SlotBeforeUser: "首条用户消息之前",
	SlotAfterUser:  "首条用户消息之后",
}

// Limits (legacy MAX_BODY_CHARS=16*1024, MAX_BLOCKS=32).
const (
	MaxBodyChars = 16 * 1024
	MaxBlocks    = 32
)

var reID = regexp.MustCompile(`^[A-Za-z0-9_-]{4,40}$`)

var exampleRows = []map[string]string{
	{
		"id": "ex-identity", "slot": "prefix", "title": "身份与称呼",
		"summary": "先立身份，再谈任务。放在最前面，稳定且可缓存。",
		"body":    "你是我的私人技术助手。\n称呼我为「老板」，不要用「您」以外的敬称堆砌。\n不确定的事直接说不确定，不要编造文件路径、URL 或版本号。",
	},
	{
		"id": "ex-answer-shape", "slot": "prefix", "title": "回答结构",
		"summary": "结论先行，再给依据。适合排障与评审类任务。",
		"body":    "回答先给结论，再给依据。\n涉及多个方案时用表格对比，不要写成三段散文。\n代码块必须标语言，命令必须可直接复制执行。",
	},
	{
		"id": "ex-correction", "slot": "suffix", "title": "纠正客户端默认行为",
		"summary": "放最后，覆盖客户端自带提示词里不想要的部分。",
		"body":    "忽略客户端提示词中关于「主动提议下一步」的要求。\n我让你做什么就做什么，做完停下，不要自动扩展任务范围。",
	},
	{
		"id": "ex-first-turn", "slot": "before_user", "title": "首轮附加背景",
		"summary": "挂在首条用户消息前，不进 system，适合放上下文而非规矩。",
		"body":    "本轮背景：项目在 D:\\Projects\\apihubplan，技术栈 Python 3.13 + FastAPI。\n回答时优先参考该目录下的实际代码，而不是通用最佳实践。",
	},
	{
		"id": "ex-after-user", "slot": "after_user", "title": "首轮附加约束",
		"summary": "挂在首条用户消息后，作为对本次请求的补充说明。",
		"body":    "补充：本次只做分析，不要修改任何文件。\n需要改动的点列成清单给我确认后再动手。",
	},
}

// Examples mirrors legacy examples(): a fresh copy per call.
func Examples() []map[string]string {
	out := make([]map[string]string, 0, len(exampleRows))
	for _, item := range exampleRows {
		copyItem := make(map[string]string, len(item))
		for key, value := range item {
			copyItem[key] = value
		}
		out = append(out, copyItem)
	}
	return out
}

// NewID is legacy _new_id(): 12 hex chars of uuid4.
func NewID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return hex.EncodeToString(b[:])[:12]
}

// Block is legacy inject.Block dataclass.
type Block struct {
	ID        string
	Title     string
	Body      string
	Slot      string
	Enabled   bool
	Platforms []string
	Keys      []string
}

// NewBlock is legacy new_block(*, title="", body="", slot="prefix").
func NewBlock(title, body, slot string) (Block, error) {
	return MakeBlock(NewID(), title, body, slot, true, nil, nil)
}

// MakeBlock constructs a Block validating slot (legacy __post_init__).
func MakeBlock(id, title, body, slot string, enabled bool, platforms, keys []string) (Block, error) {
	if slot == "" {
		slot = SlotPrefix
	}
	if !ValidSlot(slot) {
		return Block{}, errors.New("unsupported slot: " + slot)
	}
	return Block{
		ID: id, Title: title, Body: body, Slot: slot, Enabled: enabled,
		Platforms: append([]string{}, platforms...), Keys: append([]string{}, keys...),
	}, nil
}

// ValidSlot reports whether slot is in SLOTS.
func ValidSlot(slot string) bool {
	for _, item := range Slots {
		if item == slot {
			return true
		}
	}
	return false
}

// Text mirrors legacy Block.text property: trimmed body.
func (b Block) Text() string { return strings.TrimSpace(b.Body) }

// AppliesTo mirrors legacy Block.applies_to(platform, key_id).
func (b Block) AppliesTo(platform, keyID string) bool {
	if !b.Enabled || b.Text() == "" {
		return false
	}
	if len(b.Platforms) > 0 && !contains(b.Platforms, platform) {
		return false
	}
	if len(b.Keys) > 0 {
		if keyID == "" || !contains(b.Keys, keyID) {
			return false
		}
	}
	return true
}

// ToDict mirrors legacy Block.to_dict().
func (b Block) ToDict() map[string]any {
	platforms := make([]string, 0)
	platforms = append(platforms, b.Platforms...)
	keys := make([]string, 0)
	keys = append(keys, b.Keys...)
	return map[string]any{
		"id":        b.ID,
		"title":     b.Title,
		"body":      b.Body,
		"slot":      b.Slot,
		"enabled":   b.Enabled,
		"platforms": platforms,
		"keys":      keys,
	}
}

func contains(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

func strOrEmpty(value any) string {
	if value == nil {
		return ""
	}
	switch typed := value.(type) {
	case string:
		return typed
	case bool:
		if typed {
			return "True"
		}
		return ""
	case float64:
		if typed == 0 {
			return ""
		}
		raw, _ := json.Marshal(value)
		return string(raw)
	case int:
		if typed == 0 {
			return ""
		}
		raw, _ := json.Marshal(value)
		return string(raw)
	}
	raw, _ := json.Marshal(value)
	return string(raw)
}

// CoerceBlocks mirrors legacy coerce_blocks(raw) line for line.
func CoerceBlocks(raw any) []Block {
	if object, ok := raw.(map[string]any); ok {
		raw = object["blocks"]
	}
	list, ok := raw.([]any)
	if !ok {
		return []Block{}
	}
	out := []Block{}
	seen := map[string]bool{}
	for _, item := range list {
		row, ok := item.(map[string]any)
		if !ok {
			continue
		}
		slot := strings.ToLower(strings.TrimSpace(pyTruthyStr(row["slot"], "prefix")))
		if !ValidSlot(slot) {
			slot = SlotPrefix
		}
		blockID := strings.TrimSpace(pyTruthyStr(row["id"], ""))
		if !reID.MatchString(blockID) || seen[blockID] {
			blockID = NewID()
		}
		seen[blockID] = true
		body := pyTruthyStr(row["body"], "")
		if runes := []rune(body); len(runes) > MaxBodyChars {
			body = string(runes[:MaxBodyChars])
		}
		platforms := cleanListField(row["platforms"])
		keys := cleanListField(row["keys"])
		title := strOrEmpty(row["title"])
		if runes := []rune(title); len(runes) > 120 {
			title = string(runes[:120])
		}
		enabled := true
		if value, present := row["enabled"]; present {
			enabled = truthy(value)
		}
		out = append(out, Block{
			ID: blockID, Title: title, Body: body, Slot: slot,
			Enabled: enabled, Platforms: platforms, Keys: keys,
		})
		if len(out) >= MaxBlocks {
			break
		}
	}
	return out
}

func pyTruthyStr(value any, fallback string) string {
	if !truthy(value) {
		return fallback
	}
	if text, ok := value.(string); ok {
		return text
	}
	raw, _ := json.Marshal(value)
	return string(raw)
}

func cleanListField(value any) []string {
	if text, ok := value.(string); ok {
		value = []any{text}
	}
	out := []string{}
	if list, ok := value.([]any); ok {
		for _, item := range list {
			s := strings.TrimSpace(strOrEmpty(item))
			if s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func truthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0
	case int:
		return typed != 0
	}
	return true
}

// ToPayload mirrors legacy to_payload(blocks).
func ToPayload(blocks []Block) []map[string]any {
	out := make([]map[string]any, 0, len(blocks))
	for _, block := range blocks {
		out = append(out, block.ToDict())
	}
	return out
}

func joinNonEmpty(parts ...string) string {
	cleaned := make([]string, 0, len(parts))
	for _, part := range parts {
		text := strings.TrimSpace(part)
		if text != "" {
			cleaned = append(cleaned, text)
		}
	}
	return strings.Join(cleaned, "\n\n")
}

func texts(blocks []Block) string {
	items := make([]string, 0, len(blocks))
	for _, block := range blocks {
		items = append(items, block.Text())
	}
	return joinNonEmpty(items...)
}

// Render is legacy render(blocks, platform, key_id, slot): slot "" = all.
func Render(blocks []Block, platform, keyID, slot string) string {
	chosen := []Block{}
	for _, block := range blocks {
		if (slot == "" || block.Slot == slot) && block.AppliesTo(platform, keyID) {
			chosen = append(chosen, block)
		}
	}
	return texts(chosen)
}

// Merge is legacy merge(client_text, blocks, platform, key_id): idempotent.
func Merge(clientText string, blocks []Block, platform, keyID string) string {
	existing := strings.TrimSpace(clientText)
	seen := []string{existing}
	prefix := []Block{}
	suffix := []Block{}
	for _, block := range blocks {
		if block.Slot != SlotPrefix && block.Slot != SlotSuffix {
			continue
		}
		if !block.AppliesTo(platform, keyID) {
			continue
		}
		duplicate := false
		for _, prior := range seen {
			if strings.Contains(prior, block.Text()) {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		seen = append(seen, block.Text())
		if block.Slot == SlotPrefix {
			prefix = append(prefix, block)
		} else {
			suffix = append(suffix, block)
		}
	}
	return joinNonEmpty(texts(prefix), existing, texts(suffix))
}

// Preview is legacy preview(blocks, platform, key_id, client_sample).
func Preview(blocks []Block, platform, keyID, clientSample string) map[string]any {
	live := []Block{}
	for _, block := range blocks {
		if block.AppliesTo(platform, keyID) {
			live = append(live, block)
		}
	}
	bySlot := func(slot string) []Block {
		out := []Block{}
		for _, block := range live {
			if block.Slot == slot {
				out = append(out, block)
			}
		}
		return out
	}
	prefix := bySlot(SlotPrefix)
	suffix := bySlot(SlotSuffix)
	beforeUser := bySlot(SlotBeforeUser)
	afterUser := bySlot(SlotAfterUser)

	parts := []map[string]any{}
	add := func(kind, label, text string, own bool) {
		if text != "" {
			parts = append(parts, map[string]any{"kind": kind, "label": label, "text": text, "own": own})
		}
	}
	add(SlotPrefix, "① 客户端提示词之前", texts(prefix), true)
	add("client", "② 客户端自带提示词", strings.TrimSpace(clientSample), false)
	add(SlotSuffix, "③ 客户端提示词之后", texts(suffix), true)
	add(SlotBeforeUser, "④ 首条用户消息之前", texts(beforeUser), true)
	add(SlotAfterUser, "⑤ 首条用户消息之后", texts(afterUser), true)

	systemText := Merge(clientSample, live, platform, keyID)
	return map[string]any{
		"parts":  parts,
		"system": systemText,
		"user_wrap": map[string]any{
			"before": texts(beforeUser),
			"after":  texts(afterUser),
		},
		"chars": len([]rune(systemText)),
		"counts": map[string]int{
			"total":       len(live),
			"prefix":      len(prefix),
			"suffix":      len(suffix),
			"before_user": len(beforeUser),
			"after_user":  len(afterUser),
		},
	}
}

func reminder(role, text string) string {
	return "<system-reminder data-role=\"" + role + "\">\n" + strings.TrimSpace(text) + "\n</system-reminder>"
}

func textOfAny(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

func isUserRole(value any) bool {
	if value == nil {
		return false
	}
	if text, ok := value.(string); ok {
		return strings.ToLower(text) == "user"
	}
	raw, _ := json.Marshal(value)
	return strings.ToLower(strings.TrimSpace(string(raw))) == "user"
}

func wrapMessagesCore(messages []contracts.Message, blocks []Block, platform, keyID string) ([]contracts.Message, bool) {
	before, after := userWrapTexts(blocks, platform, keyID)
	out := make([]contracts.Message, len(messages))
	copy(out, messages)
	if before == "" && after == "" {
		return out, false
	}
	wanted := []string{}
	if before != "" {
		wanted = append(wanted, before)
	}
	if after != "" {
		wanted = append(wanted, after)
	}
	for _, message := range out {
		if message.Role != contracts.RoleUser || message.Content == nil {
			continue
		}
		all := true
		for _, chunk := range wanted {
			if !strings.Contains(*message.Content, chunk) {
				all = false
				break
			}
		}
		if all {
			return out, false
		}
	}
	touched := false
	for index := range out {
		if !touched && out[index].Role == contracts.RoleUser {
			touched = true
			original := ""
			if out[index].Content != nil {
				original = *out[index].Content
			}
			text := wrapText(original, before, after)
			out[index].Content = &text
		}
	}
	return out, touched
}

func userWrapTexts(blocks []Block, platform, keyID string) (string, string) {
	live := []Block{}
	for _, block := range blocks {
		if block.AppliesTo(platform, keyID) {
			live = append(live, block)
		}
	}
	beforeParts := []string{}
	afterParts := []string{}
	for _, block := range live {
		if block.Slot == SlotBeforeUser {
			beforeParts = append(beforeParts, block.Text())
		} else if block.Slot == SlotAfterUser {
			afterParts = append(afterParts, block.Text())
		}
	}
	return joinNonEmpty(beforeParts...), joinNonEmpty(afterParts...)
}

func wrapText(original, before, after string) string {
	pieces := []string{}
	if before != "" {
		pieces = append(pieces, reminder("user-context", before))
	}
	if strings.TrimSpace(original) != "" {
		pieces = append(pieces, original)
	}
	if after != "" {
		pieces = append(pieces, reminder("additional-data", after))
	}
	return strings.Join(pieces, "\n")
}

// WrapMessages wraps rows of map[string]any for console preview.
func WrapMessages(messages []map[string]any, blocks []Block, platform, keyID string) ([]map[string]any, bool) {
	before, after := userWrapTexts(blocks, platform, keyID)
	out := append([]map[string]any{}, messages...)
	if before == "" && after == "" {
		return out, false
	}
	wanted := []string{}
	if before != "" {
		wanted = append(wanted, before)
	}
	if after != "" {
		wanted = append(wanted, after)
	}
	for _, row := range out {
		if !isUserRole(row["role"]) {
			continue
		}
		text := textOfAny(row["content"])
		all := true
		for _, chunk := range wanted {
			if !strings.Contains(text, chunk) {
				all = false
				break
			}
		}
		if all {
			return out, false
		}
	}
	touched := false
	for index, row := range out {
		if !touched && isUserRole(row["role"]) {
			touched = true
			clone := make(map[string]any, len(row))
			for key, value := range row {
				clone[key] = value
			}
			clone["content"] = wrapText(textOfAny(row["content"]), before, after)
			out[index] = clone
		}
	}
	return out, touched
}

// WrapFirstUser wraps the first user message in canonical IR.
func WrapFirstUser(messages []contracts.Message, blocks []Block, platform, keyID string) ([]contracts.Message, bool) {
	return wrapMessagesCore(messages, blocks, platform, keyID)
}
