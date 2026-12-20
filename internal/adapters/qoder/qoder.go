// Package qoder ports the Qoder native adapter's wire-shape pure
// functions (legacy providers/qoder_native.py): custom base64, stable
// device ids, the envelope-line parser, the queue-refusal signal walk and
// the OpenAI-chunk -> canonical events mapper. Crypto transport, login and
// account surfaces stay out; these functions are replayable and
// differentially pinned.
package qoder

import (
	"crypto/md5"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"sort"
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// Custom alphabet used for the outbound body (legacy CUSTOM_ALPHABET).
const (
	customAlphabet = "_doRTgHZBKcGVjlvpC,@aFSx#DPuNJme&i*MzLOEn)sUrthbf%Y^w.(kIQyXqWA!"
	stdAlphabet    = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	padChar        = "$"
)

var customAlpha = []byte(customAlphabet)

// qoderEncodeTable maps each std-alphabet byte to the custom one.
var qoderEncodeTable = buildEncodeTable()

func buildEncodeTable() [256]byte {
	var table [256]byte
	for index := 0; index < 64; index++ {
		table[stdAlphabet[index]] = customAlpha[index]
	}
	table['='] = padChar[0]
	return table
}

// Encode wraps bytes in Qoder's Base64 variant: three-segment rotation
// (tail, middle, head) then the custom alphabet; '=' padding becomes '$'.
func Encode(plain []byte) string {
	std := base64.StdEncoding.EncodeToString(plain)
	n := len(std)
	a := n / 3
	rearranged := std[n-a:] + std[a:n-a] + std[:a]
	out := make([]byte, len(rearranged))
	for index := 0; index < len(rearranged); index++ {
		out[index] = qoderEncodeTable[rearranged[index]]
	}
	return string(out)
}

// Decode reverses Encode: custom alphabet back, reorder head/middle/tail
// segments to standard base64 order, then standard decode. Padded by the
// upstream for non-canonical lengths.
func Decode(encoded string) string {
	table := qoderEncodeTable
	var standard [256]byte
	for index := range standard {
		standard[index] = byte(255)
	}
	for index := 0; index < len(table); index++ {
		standard[table[index]] = byte(index)
	}
	rearranged := make([]byte, len(encoded))
	for index := 0; index < len(encoded); index++ {
		value := standard[encoded[index]]
		if value == 255 {
			return ""
		}
		rearranged[index] = value
	}
	n := len(rearranged)
	a := n / 3
	// std was [head][middle][tail]; rearranged stored [tail][middle][head].
	std := string(rearranged[n-a:]) + string(rearranged[a:n-a]) + string(rearranged[:a])
	raw, err := base64.StdEncoding.DecodeString(std)
	if err != nil {
		return ""
	}
	return string(raw)
}

// DeriveID builds the stable per-account device id in UUIDv4 shape
// (official machineId form): md5(salt:uid), version + variant nibbles.
func DeriveID(uid, salt string) string {
	seed := salt + ":" + uidOr(uid)
	sum := md5.Sum([]byte(seed))
	h := hex.EncodeToString(sum[:])
	h = h[:12] + "4" + h[13:16] + "a" + h[17:]
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// DeriveMachineToken is the urlsafe base64 of sha512("machinetoken:"+uid),
// padding stripped, first 43 chars.
func DeriveMachineToken(uid string) string {
	sum := sha512.Sum512([]byte("machinetoken:" + uid))
	encoded := base64.URLEncoding.EncodeToString(sum[:])
	return strings.TrimRight(encoded, "=")[:43]
}

// DeriveMachineType is the machine-type id in its 18-char compact form.
func DeriveMachineType(uid string) string {
	return strings.ReplaceAll(DeriveID(uid, "machinetype"), "-", "")[:18]
}

// MachineHostname builds the DESKTOP- hostname form.
func MachineHostname(uid string) string {
	sum := md5.Sum([]byte("hostname:" + uidOr(uid)))
	return "DESKTOP-" + strings.ToUpper(hex.EncodeToString(sum[:])[:7])
}

// JSONSortedCompact renders sorted-key compact JSON; the signature binds
// these exact bytes. Python's json.dumps separators are (", ", ": ") for
// objects... the legacy helper used no separators — every pair is
// "key":"value" with "," between; nil values become "".
func JSONSortedCompact(mapping map[string]any) []byte {
	keys := make([]string, 0, len(mapping))
	for key := range mapping {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		value := mapping[key]
		if value == nil {
			value = ""
		}
		parts = append(parts, jsonQuoteUnicode(key)+":"+jsonQuoteUnicode(value))
	}
	return []byte("{" + strings.Join(parts, ",") + "}")
}

func uidOr(uid string) string {
	if uid == "" {
		return "anonymous"
	}
	return uid
}

// ParseEnvelopeLine decodes one SSE line into (status_code, inner body).
// The upstream wraps every frame as
// data:{"headers":{...},"body":"<inner JSON>","statusCodeValue":200}.
func ParseEnvelopeLine(line string) (int, string) {
	text := strings.TrimSpace(line)
	if text == "" || strings.HasPrefix(text, ":") {
		return 0, ""
	}
	if strings.HasPrefix(text, "data:") {
		text = strings.TrimSpace(text[5:])
	}
	if text == "" {
		return 0, ""
	}
	var outer map[string]any
	if err := jsonUnmarshal([]byte(text), &outer); err != nil {
		return 0, ""
	}
	status := 0
	if raw, ok := outer["statusCodeValue"]; ok {
		if number, ok := toNumber(raw); ok {
			status = int(number)
		} else if str, ok := raw.(string); ok && str != "" && allDigits(str) {
			status = int(parseIntSafe(str))
		}
	}
	body := ""
	if item, ok := outer["body"].(string); ok {
		body = item
	}
	return status, body
}

// QueueSignal is one decoded queue refusal from the upstream.
type QueueSignal struct {
	QueueType        string
	ServiceAvailable bool
	WaitSeconds      int
}

// IsRiskControl reports the account risk-control tier: waiting does not
// help, the service deliberately withholds this account.
func (q QueueSignal) IsRiskControl() bool {
	return q.QueueType == "p4" && q.ServiceAvailable
}

// QueueSignalFrom walks a (possibly nested) queue envelope and returns a
// structured signal: each nesting level is a JSON document whose message
// holds the next one (up to six deep). queued either when isQueued, code
// 10605 or subCode RESOURCE_LIMIT.
func QueueSignalFrom(inner string) *QueueSignal {
	var node any
	if err := jsonUnmarshal([]byte(inner), &node); err != nil {
		return nil
	}
	queued := false
	queueType := ""
	serviceAvailable := false
	wait := 0
	for range 6 {
		dict, ok := node.(map[string]any)
		if !ok {
			return queueIf(queued, queueType, serviceAvailable, wait)
		}
		if truthyOf(dict["isQueued"]) || asString(dict["code"]) == "10605" ||
			asString(dict["subCode"]) == "RESOURCE_LIMIT" {
			queued = true
		}
		if value, ok := dict["queueType"].(string); ok && value != "" {
			queueType = value
		}
		if dict["serviceAvailable"] == true {
			serviceAvailable = true
		}
		if raw, exists := dict["retryAfterSeconds"]; exists && raw != nil {
			if seconds, ok := toNumber(raw); ok {
				wait = clampInt(int(seconds), 1, 120)
			} else if wait == 0 {
				wait = 30
			}
		}
		message := dict["message"]
		switch typed := message.(type) {
		case string:
			var next any
			if err := jsonUnmarshal([]byte(typed), &next); err != nil {
				return queueIf(queued, queueType, serviceAvailable, wait)
			}
			node = next
		case map[string]any:
			node = typed
		default:
			return queueIf(queued, queueType, serviceAvailable, wait)
		}
	}
	return queueIf(queued, queueType, serviceAvailable, wait)
}

func queueIf(queued bool, queueType string, serviceAvailable bool, wait int) *QueueSignal {
	if !queued {
		return nil
	}
	if wait == 0 {
		wait = 30
	}
	return &QueueSignal{QueueType: queueType, ServiceAvailable: serviceAvailable, WaitSeconds: wait}
}

func clampInt(value, low, high int) int {
	if value < low {
		return low
	}
	if value > high {
		return high
	}
	return value
}

// ChunkToEvents maps one inner OpenAI chunk to canonical events: reasoning
// and content deltas, tool_call fragments with dense positions, and a
// usage event that reads cached/reasoning from their details shapes.
func ChunkToEvents(chunk map[string]any) []contracts.CanonicalEvent {
	events := []contracts.CanonicalEvent{}
	choices, _ := chunk["choices"].([]any)
	if len(choices) > 0 {
		first, _ := choices[0].(map[string]any)
		delta, _ := first["delta"].(map[string]any)
		if delta != nil {
			if reasoning, ok := delta["reasoning_content"].(string); ok && reasoning != "" {
				events = append(events, contracts.CanonicalEvent{
					Type: contracts.EventTypeReasoningDelta, Delta: &reasoning,
				})
			}
			if content, ok := delta["content"].(string); ok && content != "" {
				events = append(events, contracts.CanonicalEvent{
					Type: contracts.EventTypeTextDelta, Delta: &content,
				})
			}
			if calls, ok := delta["tool_calls"].([]any); ok {
				for position, rawCall := range calls {
					call, ok := rawCall.(map[string]any)
					if !ok {
						continue
					}
					function, _ := call["function"].(map[string]any)
					if function == nil {
						function = map[string]any{}
					}
					index := position
					if typed, ok := toNumber(call["index"]); ok {
						index = int(typed)
					}
					var idPtr *string
					if id, ok := call["id"].(string); ok && id != "" {
						idPtr = &id
					}
					var namePtr *string
					if name, ok := function["name"].(string); ok && name != "" {
						namePtr = &name
					}
					events = append(events, contracts.CanonicalEvent{
						Type: contracts.EventTypeToolCallDelta,
						ToolCall: &contracts.ToolCallDelta{
							Index: index, ID: idPtr, Name: namePtr,
							ArgumentsDelta: asString(function["arguments"]),
						},
					})
				}
			}
		}
	}
	if usage, ok := chunk["usage"].(map[string]any); ok {
		cached, _ := toNumber(usage["cached_tokens"])
		if cached == 0 {
			if details, ok := usage["prompt_tokens_details"].(map[string]any); ok {
				cached, _ = toNumber(details["cached_tokens"])
			}
		}
		reasoning, _ := toNumber(usage["reasoning_tokens"])
		if reasoning == 0 {
			if details, ok := usage["completion_tokens_details"].(map[string]any); ok {
				reasoning, _ = toNumber(details["reasoning_tokens"])
			}
		}
		credits := usage["credits"]
		if credits == nil {
			if billing, ok := usage["billing"].(map[string]any); ok {
				credits = billing["credits"]
			}
		}
		var creditValue *float64
		if number, ok := toNumber(credits); ok {
			value := number
			creditValue = &value
		}
		prompt, _ := toNumber(usage["prompt_tokens"])
		completion, _ := toNumber(usage["completion_tokens"])
		events = append(events, contracts.CanonicalEvent{
			Type: contracts.EventTypeUsage,
			Usage: &contracts.Usage{
				InputTokens:     int(prompt),
				OutputTokens:    int(completion),
				CachedTokens:    int(cached),
				ReasoningTokens: int(reasoning),
				Credits:         creditValue,
				Source:          "upstream",
			},
		})
	}
	return events
}
