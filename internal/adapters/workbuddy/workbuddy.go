// Package workbuddy ports the WorkBuddy native adapter's request-side
// pure functions (legacy providers/workbuddy_native.py): the client's own
// model-prefix rule, image admission and inlining, canonical -> OpenAI
// messages, catalogue rows, bare-name stripping, free-tier guard and the
// UUIDv7 header shape. The golden stream replays through the shared
// sidecar parser, so no stream parser lives here.
package workbuddy

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// TextOnlyModels is the client's own non-multimodal list, verbatim.
var TextOnlyModels = []string{
	"glm-5.1", "glm-5.2", "glm-5.3", "hy3", "hy4",
	"deepseek-v4-flash", "deepseek-v4-pro",
}

// TextOnlyExceptions keeps these multimodal on purpose (order matters:
// the exception list wins).
var TextOnlyExceptions = []string{"glm-5.3-flash", "glm-5.3-flashx", "hy4-dev"}

// Inline image ceilings, measured from the desktop client at the 1080 tier.
const (
	MaxImageBase64Bytes = 512_000
	MaxImageRawBytes    = 384_000
	MaxImageMBPerRun    = 128
)

// ImageSuffixes are the six extensions read off disk and inlined.
var ImageSuffixes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
	".gif": "image/gif", ".webp": "image/webp", ".bmp": "image/bmp",
}

// ImageError carries a code and message, mirroring the legacy
// InvalidRequest envelopes.
type ImageError struct {
	Code    string
	Message string
}

func (e *ImageError) Error() string { return e.Message }

// MatchesModelID is the client's own prefix rule: exact match, or
// prefix- + suffix.
func MatchesModelID(model string, prefixes []string) bool {
	if model == "" {
		return false
	}
	for _, prefix := range prefixes {
		if model == prefix || strings.HasPrefix(model, prefix+"-") {
			return true
		}
	}
	return false
}

// IsTextOnlyModel mirrors isNonMultimodalModel exactly, including the
// check order: the exception list wins.
func IsTextOnlyModel(model string) bool {
	if model == "" || MatchesModelID(model, TextOnlyExceptions) {
		return false
	}
	return MatchesModelID(model, TextOnlyModels)
}

// ImageBytes measures one ImageRef's raw byte count. data: URIs are
// measured from their base64 payload (3/4 the length); file: URIs are
// measured from disk (and can error); http(s) answers 0 — never inlined.
func ImageBytes(image contracts.ImageRef) (int, error) {
	url := strings.TrimSpace(image.URL)
	if strings.HasPrefix(url, "file:") {
		data, err := ReadImageFile(url)
		if err != nil {
			return 0, err
		}
		return len(data.raw), nil
	}
	if !strings.HasPrefix(url, "data:") {
		return 0, nil
	}
	head, data, _ := strings.Cut(url, ",")
	if !strings.Contains(head, "base64") {
		return 0, nil
	}
	_ = data
	payload := url[strings.Index(url, ",")+1:]
	// len*3/4 runs a byte or two high on padding; the ceiling has the
	// headroom, so the estimate is the cheaper choice.
	return len(payload) * 3 / 4, nil
}

// FileURIToPath converts a file: URI to a local path. UNC hosts survive
// (url2pathname silently truncates them), Windows drive letters drop the
// leading slash.
func FileURIToPath(uri string) (string, error) {
	path := ""
	netloc := ""
	if at := strings.Index(uri, ":"); at >= 0 && at+3 <= len(uri) && uri[at+1:at+3] == "//" {
		netloc = uri[at+3:]
		if slash := strings.Index(netloc, "/"); slash >= 0 {
			path = netloc[slash:]
			netloc = netloc[:slash]
		}
	} else if strings.HasPrefix(uri, "file:") {
		path = uri[5:]
	}
	if !strings.HasPrefix(uri, "file:") {
		return "", &ImageError{Code: "image_path_invalid", Message: "不是 file: URI"}
	}
	if netloc != "" && !strings.EqualFold(netloc, "localhost") {
		return "//" + netloc + path, nil
	}
	if path == "" {
		return path, nil
	}
	// Windows drive letter: drop the leading slash.
	if len(path) > 2 && path[0] == '/' && path[2] == ':' {
		return path[1:], nil
	}
	return path, nil
}

type imageFile struct {
	raw  []byte
	mime string
}

// ReadImageFile reads a file: URI into (bytes, mime) with the same
// admission rules: regular file, image suffix, under the inline ceiling.
// It is deliberately not a sandbox — the gateway is bound to loopback and
// the set of readable files is the operator's own.
func ReadImageFile(uri string) (imageFile, error) {
	path, err := FileURIToPath(uri)
	if err != nil {
		return imageFile{}, err
	}
	suffix := strings.ToLower(pathSuffix(path))
	mime := ImageSuffixes[suffix]
	if mime == "" {
		return imageFile{}, &ImageError{
			Code: "image_type_unsupported",
			Message: fmt.Sprintf("本地图片只支持 %s，收到 %s",
				strings.Join(sortedSuffixes(), "/"), orElse(suffix, "无后缀")),
		}
	}
	info, err := statFile(path)
	if err != nil {
		return imageFile{}, &ImageError{Code: "image_path_invalid", Message: "本地图片不存在或不可读：" + path}
	}
	if !info.regular {
		return imageFile{}, &ImageError{Code: "image_path_invalid", Message: "本地图片不是普通文件：" + path}
	}
	if info.size > MaxImageRawBytes {
		return imageFile{}, &ImageError{
			Code: "image_too_large",
			Message: fmt.Sprintf("本地图片 %d 字节，超过内联上限 %d 字节（base64 %d 字节）；请压缩后再试",
				info.size, MaxImageRawBytes, MaxImageBase64Bytes),
		}
	}
	raw, err := readFileBytes(path)
	if err != nil {
		return imageFile{}, &ImageError{Code: "image_path_invalid", Message: "本地图片读取失败：" + path}
	}
	return imageFile{raw: raw, mime: mime}, nil
}

// CheckImages refuses images the upstream model cannot see: a text-only
// model, an oversized inline payload, or a run over the per-request
// budget. http(s) URLs are never measured.
func CheckImages(messages []contracts.Message, model string) error {
	if IsTextOnlyModel(model) {
		for _, message := range messages {
			if len(message.Images) > 0 {
				return &ImageError{
					Code:    "image_not_supported",
					Message: model + " 是纯文本模型，不接受图片输入；请移除图片或换用支持视觉的模型",
				}
			}
		}
	}
	total := 0
	for _, message := range messages {
		for _, image := range message.Images {
			size, err := ImageBytes(image)
			if err != nil {
				return err
			}
			if size == 0 {
				continue
			}
			if size > MaxImageRawBytes {
				return &ImageError{
					Code: "image_too_large",
					Message: fmt.Sprintf("单张图片 %d 字节，超过内联上限 %d 字节（base64 %d 字节，客户端 1080 档）；请压缩后再试",
						size, MaxImageRawBytes, MaxImageBase64Bytes),
				}
			}
			total += size
		}
	}
	if total > MaxImageMBPerRun*1024*1024 {
		return &ImageError{
			Code:    "image_total_too_large",
			Message: fmt.Sprintf("本次请求图片总量 %d 字节，超过 %d MB 上限；请减少图片数量", total, MaxImageMBPerRun),
		}
	}
	return nil
}

// ToOpenAIMessages maps canonical messages to the dict list the upstream
// speaks; local file: images are inlined as data: URIs here.
func ToOpenAIMessages(messages []contracts.Message) []map[string]any {
	rows := []map[string]any{}
	for _, message := range messages {
		content := ""
		if message.Content != nil {
			content = *message.Content
		}
		var bodyContent any = content
		if len(message.Images) > 0 {
			parts := []map[string]any{}
			if content != "" {
				parts = append(parts, map[string]any{"type": "text", "text": content})
			}
			for _, image := range message.Images {
				url := image.URL
				if url == "" {
					continue
				}
				if strings.HasPrefix(url, "file:") {
					file, err := ReadImageFile(url)
					if err != nil {
						continue
					}
					url = "data:" + file.mime + ";base64," + base64.StdEncoding.EncodeToString(file.raw)
				}
				detail := strings.TrimSpace(image.Detail)
				if detail == "" {
					detail = "auto"
				}
				parts = append(parts, map[string]any{
					"type":      "image_url",
					"image_url": map[string]any{"url": url, "detail": detail},
				})
			}
			if len(parts) > 0 {
				bodyContent = parts
			}
		}
		row := map[string]any{
			"role":    string(message.Role),
			"content": bodyContent,
		}
		if message.Name != "" {
			row["name"] = message.Name
		}
		if message.ToolCallID != "" {
			row["tool_call_id"] = message.ToolCallID
		}
		if len(message.ToolCalls) > 0 {
			calls := make([]any, 0, len(message.ToolCalls))
			for _, call := range message.ToolCalls {
				calls = append(calls, map[string]any{
					"id": call.ID, "type": "function",
					"function": map[string]any{"name": call.Function.Name, "arguments": call.Function.Arguments},
				})
			}
			row["tool_calls"] = calls
		}
		rows = append(rows, row)
	}
	return rows
}

// BareModelName strips the platform-qualified prefix and any realm-id
// suffix: workbuddy/deepseek-v4.1-flash -> deepseek-v4.1-flash.
func BareModelName(model string) string {
	name := strings.TrimSpace(strings.ToLower(model))
	if slash := strings.Index(name, "/"); slash >= 0 {
		if rest := name[slash+1:]; rest != "" {
			name = rest
		}
	}
	if colon := strings.LastIndex(name, ":"); colon >= 0 {
		name = name[colon+1:]
	}
	return name
}

// SecondsUntilNextMidnight is the daily-ceiling cool-down, at least one
// minute.
func SecondsUntilNextMidnight(now time.Time) int {
	local := now
	tomorrow := time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, local.Location())
	seconds := int(tomorrow.Sub(local).Seconds())
	if seconds < 60 {
		return 60
	}
	return seconds
}

// SecondsUntilHour is seconds from now to the next X:00 local time, at
// least a minute so a clock that just crossed the boundary cannot spin.
func SecondsUntilHour(hour int, now time.Time) float64 {
	target := time.Date(now.Year(), now.Month(), now.Day(), clampHour(hour), 0, 0, 0, now.Location())
	if !target.After(now) {
		target = target.AddDate(0, 0, 1)
	}
	seconds := target.Sub(now).Seconds()
	if seconds < 60 {
		return 60.0
	}
	return seconds
}

// UUID7 builds the RFC 9562 UUIDv7 shape the desktop client puts in the
// headers: 48-bit millis, version 7, 12 random bits, variant 10, 62
// random bits. The Python implementation composes a 128-bit int; Go has
// no 128-bit type, so the same bit layout is formatted directly.
func UUID7(nowMillis int64) string {
	millis := uint64(nowMillis) & ((1 << 48) - 1)
	randA := uint64(randBits(12))
	randB := uint64(randBits(62))
	// 128 bits: millis (48) | 0111 version (4) | randA (12) |
	// 10 variant (2) | randB (62).
	high := (millis << 16) | (0x7 << 12) | randA
	low := (0b10 << 62) | randB
	return formatUUIDParts(high, low)
}

func formatUUIDParts(high, low uint64) string {
	a := fmt.Sprintf("%016x%016x", high, low)
	return a[0:8] + "-" + a[8:12] + "-" + a[12:16] + "-" +
		a[16:20] + "-" + a[20:32]
}

func randBits(bits int) int64 {
	bytes := make([]byte, 8)
	_, _ = rand.Read(bytes)
	var value int64
	for _, b := range bytes {
		value = value<<8 | int64(b)
	}
	return value & ((1 << bits) - 1)
}

func clampHour(hour int) int {
	if hour < 0 {
		return 0
	}
	if hour > 23 {
		return 23
	}
	return hour
}

// CatalogModelRow renders one catalogue entry in the shape the model list
// and console expect.
func CatalogModelRow(entry map[string]any) map[string]any {
	modelID := strOr(entry["id"], "")
	efforts := anyList(entry["reasoning_efforts"])
	fixed := strOr(entry["fixed_effort"], "")
	return map[string]any{
		"id": modelID, "object": "model", "owned_by": "workbuddy",
		"display_name":             strOr(entry["name"], modelID),
		"upstream_model":           modelID,
		"context_window":           entry["context_window"],
		"context_options":          anyList(entry["context_options"]),
		"max_output_tokens":        entry["max_output_tokens"],
		"max_input_tokens":         entry["context_window"],
		"supports_image":           truthyOf(entry["supports_images"]),
		"supports_vision":          truthyOf(entry["supports_images"]),
		"supports_tools":           truthyOf(entry["supports_tools"]),
		"supports_reasoning":       truthyOf(entry["only_reasoning"]) || len(efforts) > 0 || fixed != "",
		"reasoning_efforts":        efforts,
		"default_reasoning_effort": entry["default_reasoning_effort"],
		"can_disable_thinking":     entry["can_disable_thinking"],
		"price_factor":             entry["price_factor"],
		"effective_price_factor":   entry["effective_price_factor"],
		"is_free":                  truthyOf(entry["is_free"]),
		"free":                     truthyOf(entry["is_free"]),
		"access":                   strOr(entry["access"], ""),
		"requires_plan":            truthyOf(entry["requires_plan"]),
		"tier_label":               strOr(entry["tier_label"], ""),
		"promotion":                entry["promotion"],
		"note":                     strOr(entry["description"], ""),
		"temperature":              entry["temperature"],
		"top_p":                    entry["top_p"],
	}
}

func strOr(value any, fallback string) string {
	if text, ok := value.(string); ok && text != "" {
		return text
	}
	return fallback
}

func anyList(value any) []any {
	if list, ok := value.([]any); ok {
		return list
	}
	return nil
}

func truthyOf(value any) bool {
	if b, ok := value.(bool); ok {
		return b
	}
	return false
}

func pathSuffix(path string) string {
	for i := len(path) - 1; i >= 0; i-- {
		if path[i] == '.' {
			return path[i:]
		}
	}
	return ""
}

func sortedSuffixes() []string {
	out := []string{".bmp", ".gif", ".jpeg", ".jpg", ".png", ".webp"}
	return out
}

func orElse(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

var _ = errors.New
