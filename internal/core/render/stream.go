package render

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// uuidHex returns a 32-char lowercase hex id (uuid4 shape), used for
// completion/message/response/block ids exactly like legacy uuid4().hex.
func uuidHex() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failure is unrecoverable; fall back to a clock stamp
		// so streams never crash on a machine without entropy.
		return hex.EncodeToString([]byte(time.Now().String()))[:32]
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return hex.EncodeToString(b[:])
}

func unixNow() int64 { return time.Now().Unix() }

// marshalJSON renders compact JSON without HTML escaping, matching legacy
// json.dumps(ensure_ascii=False, separators=(",", ":")). Map keys are sorted
// (Go semantics) — a different order than the legacy dict literal order but
// semantically identical and deterministic across runs.
func marshalJSON(v any) string {
	var buf jsonBuffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "null"
	}
	out := buf.Bytes()
	if n := len(out); n > 0 && out[n-1] == '\n' {
		return string(out[:n-1])
	}
	return string(out)
}

// MarshalDocument renders one complete JSON response document compactly and
// without HTML escaping — the body shape legacy JSONResponse sends for a
// buffered (non-streaming) turn. Map keys come out sorted; semantically
// identical to the legacy dict order.
func MarshalDocument(v any) (string, error) {
	var buf jsonBuffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	out := buf.Bytes()
	if n := len(out); n > 0 && out[n-1] == '\n' {
		out = out[:n-1]
	}
	return string(out), nil
}

type jsonBuffer []byte

func (b *jsonBuffer) Write(p []byte) (int, error) {
	*b = append(*b, p...)
	return len(p), nil
}

func (b jsonBuffer) Bytes() []byte { return []byte(b) }

// RenderChatStream emits the OpenAI chat.completions SSE frames for a slice
// of canonical events. The frame sequence is pinned by legacy
// render_chat_stream (announcement/repair rules preserved verbatim). The
// buffered path is the writer pipeline itself: same grammar, single source.
func RenderChatStream(events []contracts.CanonicalEvent, model string) []string {
	writer := NewChatStreamWriter(model)
	// The announcement frame lives inside the writer; the buffered path
	// collects everything, Feed results included.
	frames := append([]string{}, writer.Frames()...)
	for _, event := range events {
		frames = append(frames, writer.Feed(event, model)...)
		if writer.Closed() {
			return frames
		}
	}
	frames = append(frames, writer.Close(model)...)
	return frames
}

// RenderMessagesStream emits the Anthropic messages SSE frames for a slice
// of canonical events, pinned by legacy render_messages_stream. Note the
// finish_reason vocabulary here is Anthropic's own (end_turn/tool_use/...),
// not the normalized OpenAI set.
func RenderMessagesStream(events []contracts.CanonicalEvent, model string) []string {
	writer := NewMessagesStreamWriter(model)
	for _, event := range events {
		writer.Feed(event, model)
	}
	writer.Close(model)
	return writer.Frames()
}

// RenderResponsesStream emits the OpenAI responses SSE frames for a slice of
// canonical events, pinned by legacy render_responses_stream. The buffered
// path is the writer pipeline itself: same grammar, single source.
func RenderResponsesStream(events []contracts.CanonicalEvent, model string) []string {
	writer := NewResponsesStreamWriter(model)
	for _, event := range events {
		writer.Feed(event, model)
		if writer.Closed() {
			return writer.Frames()
		}
	}
	writer.Close(model)
	return writer.Frames()
}

type textItemState struct {
	ID          string
	OutputIndex int
	Chunks      []string
}

type toolItemState struct {
	ID          string
	OutputIndex int
	CallID      string
	Name        string
	Arguments   string
}

func joinStrings(parts []string) string {
	out := ""
	for _, p := range parts {
		out += p
	}
	return out
}

func sortedToolBlockIndexes(toolBlocks map[int]int) []int {
	out := make([]int, 0, len(toolBlocks))
	for _, v := range toolBlocks {
		out = append(out, v)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func sortedToolItems(items map[int]*toolItemState) []*toolItemState {
	out := make([]*toolItemState, 0, len(items))
	for _, v := range items {
		out = append(out, v)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].OutputIndex < out[j-1].OutputIndex; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func sseFrameJSON(v any, event string) string {
	prefix := ""
	if event != "" {
		prefix = "event: " + event + "\n"
	}
	return prefix + "data: " + marshalJSON(v) + "\n\n"
}
