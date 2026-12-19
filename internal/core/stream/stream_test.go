package stream_test

import (
	"encoding/binary"
	"encoding/json"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/stream"
)

// The cases below build real eventstream frames byte by byte (prelude,
// headers, payload, CRC trailer) — the parser must agree with the wire
// format, not with a helper that generates for it.
func header(name, value string) []byte {
	rawName := []byte(name)
	rawValue := []byte(value)
	out := []byte{byte(len(rawName))}
	out = append(out, rawName...)
	out = append(out, 7) // string
	out = binary.BigEndian.AppendUint16(out, uint16(len(rawValue)))
	out = append(out, rawValue...)
	return out
}

func frame(headers map[string]string, payload any) []byte {
	rawHeaders := []byte{}
	keys := make([]string, 0, len(headers))
	for k := range headers {
		keys = append(keys, k)
	}
	// deterministic order for stable frames
	sortStrings(keys)
	for _, k := range keys {
		rawHeaders = append(rawHeaders, header(k, headers[k])...)
	}
	var rawPayload []byte
	switch p := payload.(type) {
	case []byte:
		rawPayload = p
	default:
		rawPayload, _ = json.Marshal(payload)
	}
	total := 12 + len(rawHeaders) + len(rawPayload) + 4
	out := make([]byte, 0, total)
	out = binary.BigEndian.AppendUint32(out, uint32(total))
	out = binary.BigEndian.AppendUint32(out, uint32(len(rawHeaders)))
	out = append(out, 0, 0, 0, 0) // prelude crc, not verified
	out = append(out, rawHeaders...)
	out = append(out, rawPayload...)
	out = append(out, 0, 0, 0, 0) // message crc, not verified
	return out
}

func sortStrings(items []string) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j] < items[j-1]; j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
}

func TestSingleFrame(t *testing.T) {
	raw := frame(map[string]string{":event-type": "assistantResponseEvent"}, map[string]any{"content": "hi"})
	frames, err := (&stream.Parser{}).Feed(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 1 || frames[0].EventType != "assistantResponseEvent" {
		t.Fatalf("frames = %+v", frames)
	}
	if frames[0].Payload["content"] != "hi" || frames[0].IsException() {
		t.Error("payload/exception mismatch")
	}
}

func TestTwoFramesInOneChunk(t *testing.T) {
	raw := append(frame(map[string]string{":event-type": "a"}, map[string]any{"n": 1}),
		frame(map[string]string{":event-type": "b"}, map[string]any{"n": 2})...)
	frames, err := (&stream.Parser{}).Feed(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 2 || frames[0].EventType != "a" || frames[1].EventType != "b" {
		t.Fatalf("frames = %+v", frames)
	}
}

func TestFrameSplitAcrossChunks(t *testing.T) {
	raw := frame(map[string]string{":event-type": "metadataEvent"}, map[string]any{"stopReason": "end_turn"})
	parser := &stream.Parser{}
	collected := []stream.Frame{}
	for i := range raw {
		frames, err := parser.Feed(raw[i : i+1])
		if err != nil {
			t.Fatal(err)
		}
		collected = append(collected, frames...)
	}
	if len(collected) != 1 || collected[0].Payload["stopReason"] != "end_turn" {
		t.Fatalf("collected = %+v", collected)
	}
	if parser.PendingBytes() != 0 {
		t.Errorf("pending = %d", parser.PendingBytes())
	}
}

func TestPartialFrameIsBufferedNotParsed(t *testing.T) {
	raw := frame(map[string]string{":event-type": "a"}, map[string]any{"n": 1})
	parser := &stream.Parser{}
	frames, _ := parser.Feed(raw[:8])
	if len(frames) != 0 || parser.PendingBytes() != 8 {
		t.Fatalf("partial = %d, pending = %d", len(frames), parser.PendingBytes())
	}
	frames, err := parser.Feed(raw[8:])
	if err != nil || len(frames) != 1 {
		t.Fatalf("complete = %d, err = %v", len(frames), err)
	}
}

func TestExceptionFrameRaises(t *testing.T) {
	raw := frame(map[string]string{
		":exception-type": "ServiceUnavailableException",
		":message-type":   "exception",
	}, map[string]any{"message": "try later"})
	_, err := (&stream.Parser{}).Feed(raw)
	if err == nil {
		t.Fatal("expected exception")
	}
	streamErr, ok := err.(*stream.StreamError)
	if !ok || streamErr.ExceptionType != "ServiceUnavailableException" {
		t.Fatalf("err = %v", err)
	}
	if streamErr.Error() != "try later" {
		t.Errorf("message = %q", streamErr.Error())
	}
	if streamErr.Payload["message"] != "try later" {
		t.Errorf("payload = %v", streamErr.Payload)
	}
}

func TestExceptionFrameWithoutMessageUsesDefault(t *testing.T) {
	raw := frame(map[string]string{":exception-type": "ThrottlingException"}, map[string]any{})
	_, err := (&stream.Parser{}).Feed(raw)
	if err == nil || !strings.Contains(err.Error(), "ThrottlingException") {
		t.Errorf("err = %v", err)
	}
}

func TestHeaderlessFrameIsLegal(t *testing.T) {
	raw := frame(map[string]string{}, map[string]any{"keep": "alive"})
	frames, err := (&stream.Parser{}).Feed(raw)
	if err != nil || len(frames) != 1 {
		t.Fatalf("frames = %+v, err = %v", frames, err)
	}
	if frames[0].EventType != "" || frames[0].Payload["keep"] != "alive" {
		t.Errorf("frame = %+v", frames[0])
	}
}

func TestUnparseablePayloadIsDroppedNotFatal(t *testing.T) {
	raw := append(frame(map[string]string{":event-type": "a"}, []byte("not json")),
		frame(map[string]string{":event-type": "b"}, map[string]any{"ok": true})...)
	parser := &stream.Parser{}
	frames, err := parser.Feed(raw)
	if err != nil {
		t.Fatal(err)
	}
	if parser.Dropped != 1 || len(frames) != 2 {
		t.Fatalf("dropped = %d, frames = %d", parser.Dropped, len(frames))
	}
	if frames[0].EventType != "" || frames[1].Payload["ok"] != true {
		t.Errorf("frames = %+v", frames)
	}
}

func TestImpossibleLengthWaitsForMore(t *testing.T) {
	parser := &stream.Parser{}
	frames, _ := parser.Feed(append([]byte{0, 0, 0, 5, 0, 0, 0, 0}, make([]byte, 4)...))
	if len(frames) != 0 || parser.PendingBytes() != 12 {
		t.Errorf("frames = %d, pending = %d", len(frames), parser.PendingBytes())
	}
}

func TestEmptyChunkIsANoop(t *testing.T) {
	parser := &stream.Parser{}
	if frames, _ := parser.Feed(nil); len(frames) != 0 || parser.PendingBytes() != 0 {
		t.Error("empty chunk must be a noop")
	}
}

func TestMeteringAndContextFramesKeepPayloadShape(t *testing.T) {
	raw := append(frame(map[string]string{":event-type": "metadataEvent"},
		map[string]any{"stopReason": "end_turn", "tokenUsage": map[string]any{"outputTokens": 3}}),
		frame(map[string]string{":event-type": "contextUsageEvent"},
			map[string]any{"contextUsagePercentage": 12.5})...)
	raw = append(raw, frame(map[string]string{":event-type": "meteringEvent"},
		map[string]any{"usage": 1.25, "unit": "credit", "unitPlural": "credits"})...)
	frames, err := (&stream.Parser{}).Feed(raw)
	if err != nil || len(frames) != 3 {
		t.Fatalf("frames = %d, err = %v", len(frames), err)
	}
	if frames[0].EventType != "metadataEvent" || frames[1].EventType != "contextUsageEvent" ||
		frames[2].EventType != "meteringEvent" {
		t.Errorf("events = %v", frames)
	}
	if frames[1].Payload["contextUsagePercentage"] != 12.5 ||
		frames[2].Payload["unitPlural"] != "credits" {
		t.Error("payloads mismatch")
	}
}

// -- SSE ---------------------------------------------------------------------

func TestSSEBasicRecord(t *testing.T) {
	records := stream.ParseSSE("event: message\ndata: {\"a\":1}\n\n")
	if len(records) != 1 || records[0].Event != "message" {
		t.Fatalf("records = %+v", records)
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(records[0].Data), &data); err != nil || data["a"].(float64) != 1 {
		t.Errorf("data = %q", records[0].Data)
	}
}

func TestSSEDataOnly(t *testing.T) {
	records := stream.ParseSSE("data: hello\n\n")
	if len(records) != 1 || records[0].Event != "" || records[0].Data != "hello" {
		t.Errorf("records = %+v", records)
	}
}

func TestSSEMultilineDataJoinsWithNewline(t *testing.T) {
	if records := stream.ParseSSE("data: line1\ndata: line2\n\n"); records[0].Data != "line1\nline2" {
		t.Errorf("data = %q", records[0].Data)
	}
}

func TestSSECRLFAndCommentLines(t *testing.T) {
	records := stream.ParseSSE(": keep-alive\r\nevent: x\r\ndata: 1\r\n\r\n")
	if len(records) != 1 || records[0].Event != "x" || records[0].Data != "1" {
		t.Errorf("records = %+v", records)
	}
}

func TestSSESplitAcrossChunks(t *testing.T) {
	parser := &stream.SseParser{}
	if records := parser.Feed("event: x\ndata: "); len(records) != 0 {
		t.Fatal("partial must not emit")
	}
	records := parser.Feed("1\n\n")
	if len(records) != 1 || records[0].Event != "x" || records[0].Data != "1" {
		t.Errorf("records = %+v", records)
	}
}

func TestSSETwoRecordsOneChunk(t *testing.T) {
	records := stream.ParseSSE("data: a\n\ndata: b\n\n")
	if len(records) != 2 || records[0].Data != "a" || records[1].Data != "b" {
		t.Errorf("records = %+v", records)
	}
}

func TestSSEIDAndRetryAreCarried(t *testing.T) {
	records := stream.ParseSSE("id: 7\nretry: 1000\ndata: x\n\n")
	if records[0].ID != "7" || records[0].Retry != "1000" {
		t.Errorf("record = %+v", records[0])
	}
}

func TestSSELeadingSpaceStrippedOnce(t *testing.T) {
	if records := stream.ParseSSE("data:  two\n\n"); records[0].Data != " two" {
		t.Errorf("data = %q", records[0].Data)
	}
}

func TestSSETrailingRecordWithoutBlankLineIsNotEmitted(t *testing.T) {
	if records := stream.ParseSSE("data: x\n"); len(records) != 0 {
		t.Errorf("records = %+v", records)
	}
}
