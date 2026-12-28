package zcode

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/classify"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/promptkit"
)

// UpstreamError is one classified upstream failure with its own
// envelope. qoder aliases this type so the dispatch layer surfaces both
// platforms through one shape.
type UpstreamError struct {
	Status    int
	Code      string
	Type      string
	Message   string
	Retryable bool
	Cause     error
	// Headers carries per-error response headers (today Retry-After on a
	// classified rate limit).
	Headers map[string]string
	// Decision is the classified verdict behind this error (legacy
	// ApiError.decision): the route-level retry executor and the cooldown
	// gate read it instead of re-deriving one from the code alone, which
	// would lose headers the response carried.
	Decision *classify.FailureDecision
}

func (e *UpstreamError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Cause != nil {
		return e.Cause.Error()
	}
	return "upstream error"
}

// HTTPStatus exposes the typed status the dispatch layer surfaces.
func (e *UpstreamError) HTTPStatus() int { return e.Status }

// Transport is the HTTP seam: one round trip, byte bodies in and out.
type Transport interface {
	Do(method, url string, headers map[string]string, body []byte) (*Response, error)
}

// Response is a complete buffered upstream answer.
type Response struct {
	StatusCode int
	Headers    map[string]string
	Body       []byte
}

// HTTPTransport is the production round-trip.
type HTTPTransport struct {
	Timeout time.Duration
	Client  *http.Client
}

func (t *HTTPTransport) client() *http.Client {
	if t.Client != nil {
		return t.Client
	}
	return &http.Client{Timeout: t.Timeout}
}

func (t *HTTPTransport) Do(method, url string, headers map[string]string, body []byte) (*Response, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		return nil, err
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	raw, err := t.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer raw.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(raw.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	flat := map[string]string{}
	for name, values := range raw.Header {
		if len(values) > 0 {
			flat[http.CanonicalHeaderKey(name)] = values[0]
		}
	}
	return &Response{StatusCode: raw.StatusCode, Headers: flat, Body: payload}, nil
}

// Account carries the credentials the direct client uses.
type Account struct {
	Token            string
	DeviceMID        string
	CodingPlanAPIKey string
}

// Client performs one direct zcode turn: build the wire body, send it
// with the fingerprint headers, and stream the canonical events out.
type Client struct {
	BaseURL      string
	Account      Account
	Transport    Transport
	Sections     []promptkit.PromptSection
	PrefixSource string
	Catalog      []CatalogEntry
}

// MessagesURL is the Anthropic Messages endpoint.
func (c *Client) MessagesURL() string {
	if c.BaseURL == "" {
		c.BaseURL = Origin
	}
	return strings.TrimRight(c.BaseURL, "/") + MESSAGESPath
}

// Stream runs the full direct turn. contract requests were parsed by the
// caller (ParseChat), the connection failure / non-SSE / HTTP error cases
// raise as *UpstreamError exactly like the legacy _http_error path.
func (c *Client) Stream(request contracts.CanonicalRequest, emit func(contracts.CanonicalEvent) error) *UpstreamError {
	session := UUIDv4()
	body := BuildBody(request, c.Sections, c.PrefixSource, c.Catalog, c.Account.DeviceMID, session, nil)
	payload, err := json.Marshal(body)
	if err != nil {
		return &UpstreamError{Status: 500, Code: "internal_error", Message: err.Error()}
	}
	headers := Headers(c.Account.Token, c.Account.DeviceMID, session, c.Account.CodingPlanAPIKey)
	response, transportErr := c.Transport.Do("POST", c.MessagesURL(), headers, payload)
	if transportErr != nil {
		network := classify.NetworkFailure()
		return &UpstreamError{
			Status: 504, Code: "upstream_timeout", Type: "upstream_error",
			Message:   "zcode transport error: " + transportErr.Error(),
			Retryable: true, Cause: transportErr, Decision: &network,
		}
	}
	if response.StatusCode >= 400 {
		return classifyHTTPError(response.StatusCode, response.Body)
	}
	if contentType := response.Headers["Content-Type"]; contentType != "" && !strings.Contains(contentType, "text/event-stream") {
		return classifyBusinessError(response.Body)
	}
	driver := NewStreamDriver()
	frames := splitSSE(string(response.Body))
	for _, frame := range frames {
		events := driver.Feed(frame.event, frame.payload)
		for _, event := range events {
			// A mid-stream error is terminal: deliver and stop.
			if err := emit(event); err != nil {
				return &UpstreamError{Status: 502, Code: "upstream_error", Message: err.Error(), Cause: err}
			}
			if event.Type == contracts.EventTypeError {
				return nil
			}
		}
	}
	for _, event := range driver.Close() {
		if err := emit(event); err != nil {
			return &UpstreamError{Status: 502, Code: "upstream_error", Message: err.Error(), Cause: err}
		}
	}
	return nil
}

type sseFrame struct {
	event   string
	payload map[string]any
}

func splitSSE(raw string) []sseFrame {
	frames := []sseFrame{}
	event := "message"
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "event:") {
			event = strings.TrimSpace(line[6:])
			if event == "" {
				event = "message"
			}
		} else if strings.HasPrefix(line, "data:") {
			data := strings.TrimSpace(line[5:])
			if data == "" || data == "[DONE]" {
				continue
			}
			var payload map[string]any
			if err := json.Unmarshal([]byte(data), &payload); err != nil {
				continue
			}
			frames = append(frames, sseFrame{event: event, payload: payload})
		}
	}
	return frames
}

func classifyHTTPError(statusCode int, raw []byte) *UpstreamError {
	detail := string(raw)
	if len(detail) > 500 {
		detail = detail[:500]
	}
	decision := classify.Decide(statusCode, parseAny(raw), "zcode", nil)
	message := "zcode returned HTTP " + itoa(statusCode) + ": " + detail
	if decision.Code != "" {
		return &UpstreamError{
			Status: decision.HTTPStatus, Code: decision.Code,
			Type: decision.ErrorType, Message: message,
			Retryable: decision.Retryable, Decision: &decision,
		}
	}
	return &UpstreamError{Status: statusCode, Code: "upstream_error", Type: "upstream_error", Message: message}
}

func classifyBusinessError(raw []byte) *UpstreamError {
	payload := parseAny(raw)
	dict, ok := payload.(map[string]any)
	if !ok {
		return &UpstreamError{
			Status: 502, Code: "upstream_error", Type: "upstream_error",
			Message: "zcode returned a non-stream response: " + truncate(string(raw), 300),
		}
	}
	code, present := dict["code"]
	if !present || code == nil || code == float64(0) || code == "0" {
		return &UpstreamError{
			Status: 502, Code: "upstream_error", Type: "upstream_error",
			Message: "zcode returned a non-stream response: " + truncate(string(raw), 300),
		}
	}
	msg := stringOf(dict["msg"])
	if msg == "" {
		msg = stringOf(dict["message"])
	}
	decision := classify.Decide(200, dict, "zcode", nil)
	full := strings.TrimSpace("zcode code=" + anyString(code) + " " + msg)
	return &UpstreamError{
		Status: decision.HTTPStatus, Code: decision.Code,
		Type: decision.ErrorType, Message: full, Retryable: decision.Retryable,
		Decision: &decision,
	}
}

// AuthFailure mirrors legacy _auth_failure: a dead credential rather than
// a quota/param problem.
func AuthFailure(statusCode int, raw []byte) bool {
	decision := classify.Decide(statusCode, parseAny(raw), "zcode", nil)
	return decision.ErrorClass == classify.ClassAuthExpired
}

func parseAny(raw []byte) any {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil
	}
	return value
}

func anyString(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case float64:
		return itoa(int(typed))
	}
	return ""
}

func truncate(text string, max int) string {
	if len(text) > max {
		return text[:max]
	}
	return text
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}
