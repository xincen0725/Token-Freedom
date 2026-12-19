package trae

import (
	"encoding/base64"
	"strconv"
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// msgView is the local role view of one canonical message for flattening.
type msgView struct {
	role       string
	content    string
	toolCallID string
	calls      []callPair
	images     []string
}

type callPair struct {
	id   string
	name string
	args string
}

func viewOf(message contracts.Message) msgView {
	content := message.Text()
	view := msgView{role: string(message.Role), content: content, toolCallID: message.ToolCallID}
	for _, image := range message.Images {
		view.images = append(view.images, image.URL)
	}
	for _, call := range message.ToolCalls {
		view.calls = append(view.calls, callPair{id: call.ID, name: call.Function.Name, args: call.Function.Arguments})
	}
	return view
}

// ImageNote is a text stand-in for an image the model cannot see.
func ImageNote(url string, uploaded bool) string {
	head := strings.TrimSpace(url)
	mime := "image/png"
	size := 0
	if strings.HasPrefix(head, "data:") {
		meta, _, payload := partitionURI(head)
		if idx := strings.Index(meta, ";"); idx >= 0 {
			mime = meta[:idx]
		} else {
			mime = meta
		}
		if mime == "" {
			mime = "image/png"
		}
		if strings.Contains(meta, ";base64") {
			if decoded, err := b64Decode(payload); err == nil {
				size = len(decoded)
			}
		} else {
			size = len(payload)
		}
	} else if strings.HasPrefix(head, "http://") || strings.HasPrefix(head, "https://") {
		mime = "image/url"
		size = len(head)
	} else {
		return "[图片：格式未知，未传给模型]"
	}
	if uploaded {
		return "[图片：" + mime + "，" + sizeText(mime, size) + "（已上传，但当前通道未投递给模型）]"
	}
	return "[图片：" + mime + "，" + sizeText(mime, size) + "（上传失败，图未传给模型）]"
}

func sizeText(mime string, size int) string {
	if mime == "image/url" {
		return "远程地址"
	}
	return strconv.Itoa(size) + " 字节"
}

func b64Decode(payload string) ([]byte, error) {
	return base64.StdEncoding.DecodeString(payload)
}

func partitionURI(text string) (string, string, string) {
	idx := strings.Index(text, ",")
	if idx < 0 {
		return text, "", ""
	}
	return text[:idx], text[idx+1:], text[idx+1:]
}

// CapBlock cuts a block to limit characters with a traceable marker. The
// limit counts characters (the legacy len(text) rule), so the cut must slice
// on rune boundaries, not bytes.
func CapBlock(text string, limit int) string {
	runes := []rune(text)
	if limit <= 0 || len(runes) <= limit {
		return text
	}
	marker := "\n\n…[前文已压缩，原文 " + strconv.Itoa(len(runes)) + " 字符]"
	keep := limit - len([]rune(marker))
	if keep > 0 {
		return string(runes[:keep]) + marker
	}
	return strings.TrimSpace(marker)
}

// FlattenMessages renders the conversation as one agent prompt. A lone user
// turn passes through untouched.
func FlattenMessages(messages []contracts.Message, policy map[string]any, imagesUploaded bool) string {
	views := make([]msgView, 0, len(messages))
	for _, message := range messages {
		views = append(views, viewOf(message))
	}
	if len(views) == 1 && views[0].role == "user" {
		return viewContent(views[0], false)
	}
	// tool_call_id -> tool name so results are labelled.
	callNames := map[string]string{}
	for _, view := range views {
		for _, call := range view.calls {
			if call.id != "" {
				callNames[call.id] = call.name
			}
		}
	}
	enabled := policy != nil && policy["enabled"] == true
	triggerTokens := 0
	if enabled {
		triggerTokens = asNum(policy["trigger_tokens"])
	}
	overTrigger := enabled && estimateMessages(views) > triggerTokens
	keepLast := 0
	if overTrigger {
		keepLast = asNum(policy["keep_last"])
		if keepLast == 0 && policy["keep_last"] == nil {
			keepLast = CompressKeepLast
		}
	}
	perMsg := 0
	if overTrigger {
		budgetPerMsg := CompressPerMsgChars
		if policy["per_msg_chars"] != nil {
			budgetPerMsg = asNum(policy["per_msg_chars"])
		}
		perMsg = capForBudget(views, triggerTokens, keepLast, budgetPerMsg)
	}
	protectedFrom := len(views)
	if overTrigger {
		protectedFrom = len(views) - keepLast
		if protectedFrom < 0 {
			protectedFrom = 0
		}
	}
	lastUserIndex := -1
	for position, view := range views {
		if view.role == "user" {
			lastUserIndex = position
		}
	}
	blocks := []string{}
	for index, view := range views {
		limit := 0
		if enabled && perMsg > 0 && view.role != "system" && index < protectedFrom {
			limit = perMsg
		}
		switch view.role {
		case "system":
			blocks = append(blocks, "[system]\n"+viewContent(view, false))
		case "user":
			uploaded := imagesUploaded && index == lastUserIndex
			blocks = append(blocks, "[user]\n"+CapBlock(viewContent(view, uploaded), limit))
		case "assistant":
			text := CapBlock(view.content, limit)
			if len(view.calls) > 0 {
				rendered := []string{}
				for _, call := range view.calls {
					rendered = append(rendered, call.name+"("+call.args+")")
				}
				text = strings.TrimSpace(text + "\n[tool_calls] " + strings.Join(rendered, "; "))
			}
			blocks = append(blocks, "[assistant]\n"+text)
		case "tool":
			label := callNames[view.toolCallID]
			if label == "" {
				label = "tool"
			}
			blocks = append(blocks, "[tool result: "+label+"]\n"+CapBlock(view.content, limit))
		}
	}
	return strings.Join(blocks, "\n\n")
}

func viewContent(view msgView, imagesUploaded bool) string {
	notes := []string{}
	for _, image := range view.images {
		notes = append(notes, ImageNote(image, imagesUploaded))
	}
	text := view.content
	if len(notes) == 0 {
		return text
	}
	if text == "" {
		return strings.Join(notes, "\n")
	}
	return strings.TrimSpace(text + "\n" + strings.Join(notes, "\n"))
}

// Constants shared with the legacy COMPRESS_* values.
const (
	CompressKeepLast    = 8
	CompressPerMsgChars = 1200
	CompressFloorChars  = 40
)

// capForBudget tightens the per-message cap until the flattened prompt fits.
func capForBudget(views []msgView, budgetTokens, keepLast, perMsg int) int {
	cap := perMsg
	if cap < 1 {
		cap = 1
	}
	protectedFrom := len(views) - keepLast
	if protectedFrom < 0 {
		protectedFrom = 0
	}
	for round := 0; round < 12; round++ {
		chars := 0
		for index, view := range views {
			text := viewContent(view, false)
			if index < protectedFrom && view.role != "system" {
				text = CapBlock(text, cap)
			}
			chars += len(text)
		}
		if float64(chars)*0.6 <= float64(budgetTokens) {
			return cap
		}
		next := int(float64(cap) * ratio(budgetTokens, chars))
		if next >= cap {
			next = cap - 100
		}
		if next < CompressFloorChars {
			next = CompressFloorChars
		}
		cap = next
		if cap <= CompressFloorChars {
			return cap
		}
	}
	return cap
}

func ratio(budgetTokens, chars int) float64 {
	denominator := float64(chars) * 0.6
	if denominator < 1 {
		denominator = 1
	}
	r := float64(budgetTokens) / denominator
	if r < 0.35 {
		r = 0.35
	}
	return r
}

// estimateMessages is the token heuristic: CJK ~0.6, other ~0.3, rounded up.
func estimateMessages(views []msgView) int {
	total := 0
	for _, view := range views {
		total += 2 // message overhead
		total += estimateText(view.role)
		total += estimateText(view.content)
		for _, call := range view.calls {
			total += estimateText(call.name) + estimateText(call.args) + 2
		}
	}
	return total
}

func estimateText(text string) int {
	if text == "" {
		return 0
	}
	cjk := 0
	for _, r := range text {
		if r >= 0x4E00 && r <= 0x9FFF {
			cjk++
		}
	}
	other := len([]rune(text)) - cjk
	return ceilInt(float64(cjk)*0.6 + float64(other)*0.3)
}

func ceilInt(v float64) int {
	i := int(v)
	if v > float64(i) {
		return i + 1
	}
	return i
}

func asNum(v any) int {
	if v == nil {
		return 0
	}
	switch num := v.(type) {
	case float64:
		return int(num)
	case int:
		return num
	default:
		return 0
	}
}
