// Package stream ports the legacy core/stream.py framers (P2 module #6c, the
// service-layer slice): the AWS eventstream binary framer and the SSE record
// framer. Framing is a transport concern shared by every native adapter —
// the Kiro runtime speaks eventstream; the plain relays speak SSE.
package stream

import (
	"encoding/binary"
	"encoding/json"
	"strings"
)

const (
	preludeLen  = 12
	trailerLen  = 4
	minFrameLen = preludeLen + trailerLen
)

// valueTypeString is the AWS header value type for UTF-8 strings.
const valueTypeString = 7

// StreamError reports an exception frame; the stream is over. The caller
// decides what the exception type maps to — this layer only reports the wire.
type StreamError struct {
	ExceptionType string
	Payload       map[string]any
	EventType     string
	message       string
}

func (e *StreamError) Error() string {
	if e.message == "" {
		return "stream error: " + e.ExceptionType
	}
	return e.message
}

// Frame is one decoded eventstream frame. EventType is "" for headerless
// frames (legal; some services use them for keep-alives).
type Frame struct {
	EventType  string
	Payload    map[string]any
	Headers    map[string]string
	RawPayload []byte
}

// IsException reports whether the frame carries :exception-type.
func (f Frame) IsException() bool {
	_, ok := f.Headers[":exception-type"]
	return ok
}

// Parser is the incremental AWS eventstream framer. Feed it whatever the
// socket returned; partial frames are kept, impossible length fields mean
// "need more bytes", and CRC values are exposed as data order only (not
// verified — the client parser does not verify them either).
type Parser struct {
	buffer []byte
	// Dropped counts frames whose payload failed to JSON-decode.
	Dropped int
}

// Feed appends chunk and returns every frame now complete.
func (p *Parser) Feed(chunk []byte) ([]Frame, error) {
	if len(chunk) > 0 {
		p.buffer = append(p.buffer, chunk...)
	}
	frames := []Frame{}
	for {
		frame, err := p.takeOne()
		if frame == nil {
			return frames, err
		}
		frames = append(frames, *frame)
	}
}

func (p *Parser) takeOne() (*Frame, error) {
	if len(p.buffer) < minFrameLen {
		return nil, nil
	}
	totalLen := int(binary.BigEndian.Uint32(p.buffer[0:4]))
	headersLen := int(binary.BigEndian.Uint32(p.buffer[4:8]))
	if totalLen < minFrameLen || headersLen > totalLen-preludeLen {
		// Not a frame boundary we understand: wait for more bytes.
		return nil, nil
	}
	if len(p.buffer) < totalLen {
		return nil, nil
	}
	raw := append([]byte{}, p.buffer[:totalLen]...)
	p.buffer = p.buffer[totalLen:]

	headers := parseHeaders(raw, preludeLen, preludeLen+headersLen)
	payloadStart := preludeLen + headersLen
	payloadEnd := totalLen - trailerLen
	rawPayload := raw[payloadStart:payloadEnd]

	eventType := headers[":event-type"]
	if exceptionType, ok := headers[":exception-type"]; ok {
		payload := decodeJSON(rawPayload)
		message := ""
		if payload != nil {
			message = firstNonEmpty(asString(payload["message"]), asString(payload["Message"]))
		}
		if message == "" {
			message = "stream error: " + exceptionType
		}
		return nil, &StreamError{
			ExceptionType: exceptionType,
			Payload:       payload,
			EventType:     eventType,
			message:       message,
		}
	}
	payload := decodeJSON(rawPayload)
	if payload == nil {
		// A frame we cannot read is dropped rather than aborting the stream.
		p.Dropped++
		return &Frame{Headers: headers, RawPayload: rawPayload}, nil
	}
	return &Frame{EventType: eventType, Payload: payload, Headers: headers, RawPayload: rawPayload}, nil
}

// PendingBytes reports buffered bytes from a frame that has not arrived yet.
func (p *Parser) PendingBytes() int { return len(p.buffer) }

func parseHeaders(raw []byte, start, end int) map[string]string {
	headers := map[string]string{}
	cursor := start
	for cursor < end {
		if cursor >= end {
			break
		}
		nameLen := int(raw[cursor])
		cursor++
		nameEnd := cursor + nameLen
		if nameEnd >= end {
			break
		}
		name := string(raw[cursor:nameEnd])
		cursor = nameEnd
		if cursor >= end {
			break
		}
		valueType := int(raw[cursor])
		cursor++
		if valueType != valueTypeString {
			next := skipValue(raw, cursor, end, valueType)
			if next < 0 {
				break
			}
			cursor = next
			continue
		}
		if cursor+2 > end {
			break
		}
		valueLen := int(binary.BigEndian.Uint16(raw[cursor : cursor+2]))
		cursor += 2
		valueEnd := cursor + valueLen
		if valueEnd > end {
			break
		}
		headers[name] = string(raw[cursor:valueEnd])
		cursor = valueEnd
	}
	return headers
}

func skipValue(raw []byte, cursor, end, valueType int) int {
	if valueType == 0 || valueType == 1 { // bool true/false, no payload
		return cursor
	}
	fixed := map[int]int{2: 1, 3: 2, 4: 4, 5: 8, 8: 8, 9: 16}[valueType]
	if fixed != 0 {
		if cursor+fixed <= end {
			return cursor + fixed
		}
		return -1
	}
	if valueType == 6 || valueType == 7 { // byte array / string, u16-prefixed
		if cursor+2 > end {
			return -1
		}
		length := int(binary.BigEndian.Uint16(raw[cursor : cursor+2]))
		next := cursor + 2 + length
		if next <= end {
			return next
		}
		return -1
	}
	return -1
}

func decodeJSON(raw []byte) map[string]any {
	if len(raw) == 0 {
		return map[string]any{}
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil
	}
	if dict, ok := value.(map[string]any); ok {
		return dict
	}
	return nil
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// SseRecord is one SSE record: the event name and the joined data payload.
type SseRecord struct {
	Event string
	Data  string
	ID    string
	Retry string
}

// SseParser is the incremental SSE framer, kept deliberately close to the
// spec: a record ends at a blank line, multiple data: lines join with \n,
// and a leading space after the colon is stripped. Comment lines are ignored.
type SseParser struct {
	buffer string
	event  string
	data   []string
	id     string
	retry  string
}

// Feed appends chunk and returns every record now complete.
func (s *SseParser) Feed(chunk string) []SseRecord {
	if chunk != "" {
		s.buffer += chunk
	}
	records := []SseRecord{}
	for {
		newline := strings.Index(s.buffer, "\n")
		if newline < 0 {
			return records
		}
		line := s.buffer[:newline]
		s.buffer = s.buffer[newline+1:]
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			if record := s.flush(); record != nil {
				records = append(records, *record)
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, has := strings.Cut(line, ":")
		if has && strings.HasPrefix(value, " ") {
			value = value[1:]
		}
		switch field {
		case "event":
			s.event = value
		case "data":
			s.data = append(s.data, value)
		case "id":
			s.id = value
		case "retry":
			s.retry = value
		}
	}
}

func (s *SseParser) flush() *SseRecord {
	if len(s.data) == 0 && s.event == "" {
		return nil
	}
	record := &SseRecord{
		Event: s.event,
		Data:  strings.Join(s.data, "\n"),
		ID:    s.id,
		Retry: s.retry,
	}
	s.event = ""
	s.data = nil
	s.id = ""
	s.retry = ""
	return record
}

// ParseSSE frames a complete SSE body in one call.
func ParseSSE(text string) []SseRecord {
	return (&SseParser{}).Feed(text)
}
