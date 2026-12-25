// Package qoder — P6 direct client: full-stream turn, queue retry
// loop, and classified refusals (legacy providers/qoder_native.py
// _stream lines 2850-2997).
package qoder

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/classify"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// Queue budget constants from the legacy adapter.
const (
	QueueWaitBudgetSeconds = 600
	QueueMaxRounds         = 6
)

// UpstreamError is one classified qoder failure with its own envelope.
// Status/Code/Type/Retryable are shared with the legacy UpstreamError so
// the dispatch layer can surface it without adapter-specific code.
type UpstreamError = zcode.UpstreamError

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

// HTTPTransport is the production round trip.
type HTTPTransport struct {
	Timeout time.Duration
	client  *zcode.HTTPTransport
}

// Do reuses the zcode transport so both platforms share one read cap.
func (t *HTTPTransport) Do(method, url string, headers map[string]string, body []byte) (*Response, error) {
	inner := &zcode.HTTPTransport{Timeout: t.Timeout}
	reply, err := inner.Do(method, url, headers, body)
	if err != nil {
		return nil, err
	}
	return &Response{StatusCode: reply.StatusCode, Headers: reply.Headers, Body: reply.Body}, nil
}

// Client performs one direct qoder turn: build the wire body, COSY-sign
// it, send the custom-encoded bytes, and stream the canonical events.
type Client struct {
	BaseURL   string
	Account   CosyAccount
	Transport Transport
	Session   *CosySession
	Catalog   map[string]map[string]any
	Timeout   time.Duration
}

// resolvedSession builds the signing session lazily.
func (c *Client) resolvedSession() (*CosySession, error) {
	if c.Session != nil {
		return c.Session, nil
	}
	session, err := NewCosySession(c.Account)
	if err != nil {
		return nil, err
	}
	c.Session = session
	return session, nil
}

// gatewaysInOrder is the intl gateway attempt order; the caller's
// BaseURL replaces the first hop.
func (c *Client) gatewayURLs() []string {
	if c.BaseURL == "" {
		return []string{"https://api3.qoder.sh", "https://api2.qoder.sh", "https://api1.qoder.sh"}
	}
	return []string{strings.TrimRight(c.BaseURL, "/")}
}

// Stream runs the full direct turn with the queue retry loop:
//
//	build body -> COSY headers -> qoder-encoded body -> POST
//	 3xx/4xx/5xx  -> queue signal? wait within budget and rebuild (new
//	                ids every round: the upstream rejects duplicates)
//	             -> else classified refusal
//	 envelope lines -> chunk events, finish tracked, [DONE] closes
func (c *Client) Stream(request contracts.CanonicalRequest, emit func(contracts.CanonicalEvent) error) *UpstreamError {
	session, err := c.resolvedSession()
	if err != nil {
		return &UpstreamError{Status: 500, Code: "internal_error", Message: err.Error()}
	}
	queueStart := time.Now()
	rounds := 0
	for {
		queueWait := 0
		finish := "stop"
		// A retry must be a NEW request: reused request_id /
		// chat_record_id answer "Duplicate request" (measured note).
		body, modelKey := BuildBody(request, c.Account, c.Catalog, nil, nil)
		rawBody, err := json.Marshal(body)
		if err != nil {
			return &UpstreamError{Status: 500, Code: "internal_error", Message: err.Error()}
		}
		encoded := Encode(rawBody)
		gateway := c.gatewayURLs()[0]
		url := gateway + CHATPath
		headers := session.Headers(encoded, url, modelKey)

		transport := c.transport()
		response, transportErr := transport.Do("POST", url, headers, []byte(encoded))
		if transportErr != nil {
			return &UpstreamError{
				Status: 502, Code: "upstream_timeout", Type: "upstream_error",
				Message:   "qoder transport error: " + transportErr.Error(),
				Retryable: true, Cause: transportErr,
			}
		}
		if response.StatusCode >= 400 {
			detail := string(response.Body)
			signal := QueueSignalFrom(detail)
			if signal != nil {
				if signal.IsRiskControl() {
					// p4 + serviceAvailable=true is account
					// risk-control: waiting does not help.
					return &UpstreamError{
						Status: 403, Code: "risk_control",
						Message: "qoder 账号被上游风控限流（p4 档），网关侧无法解除，请换账号或等待上游解除限制",
					}
				}
				if queueBudgetLeft(queueStart, rounds, signal.WaitSeconds) {
					rounds++
					time.Sleep(time.Duration(signal.WaitSeconds) * time.Second)
					continue
				}
				return &UpstreamError{
					Status: 503, Code: "upstream_queued",
					Message: "qoder queue budget exhausted",
				}
			}
			return refusalError(response.StatusCode, []byte(detail))
		}
		for _, line := range strings.Split(string(response.Body), "\n") {
			status, inner := ParseEnvelopeLine(line)
			if status != 0 && status != 200 {
				signal := QueueSignalFrom(inner)
				if signal != nil && signal.IsRiskControl() {
					return &UpstreamError{
						Status: 403, Code: "risk_control",
						Message: "qoder 账号被上游风控限流（p4 档），网关侧无法解除，请换账号或等待上游解除限制",
					}
				}
				if signal != nil && queueBudgetLeft(queueStart, rounds, signal.WaitSeconds) {
					rounds++
					queueWait = signal.WaitSeconds
					break
				}
				return refusalError(status, []byte(inner))
			}
			if inner == "" {
				continue
			}
			if inner == "[DONE]" {
				if err := emit(contracts.CanonicalEvent{Type: contracts.EventTypeDone, FinishReason: finish}); err != nil {
					return &UpstreamError{Status: 502, Code: "upstream_error", Message: err.Error(), Cause: err}
				}
				return nil
			}
			var chunk map[string]any
			if err := json.Unmarshal([]byte(inner), &chunk); err != nil {
				continue
			}
			// The inner chunk carries the OpenAI finish reason, so a
			// tool turn is not reported as "stop".
			if choices, ok := chunk["choices"].([]any); ok && len(choices) > 0 {
				if choice, ok := choices[0].(map[string]any); ok {
					if reason, ok := choice["finish_reason"].(string); ok && reason != "" {
						finish = reason
					}
				}
			}
			for _, event := range ChunkToEvents(chunk) {
				if err := emit(event); err != nil {
					return &UpstreamError{Status: 502, Code: "upstream_error", Message: err.Error(), Cause: err}
				}
			}
		}
		if queueWait > 0 {
			time.Sleep(time.Duration(queueWait) * time.Second)
			continue
		}
		return nil
	}
}

func (c *Client) transport() Transport {
	if c.Transport != nil {
		return c.Transport
	}
	return &HTTPTransport{Timeout: c.Timeout}
}

// queueBudgetLeft ports _queue_budget_left: a p3 retry must fit the
// time and round budget.
func queueBudgetLeft(start time.Time, rounds, wait int) bool {
	if rounds >= QueueMaxRounds {
		return false
	}
	elapsed := time.Since(start)
	return elapsed+time.Duration(wait)*time.Second <= QueueWaitBudgetSeconds*time.Second
}

// refusalError ports refusal_error: classify the refusal envelope into
// an *UpstreamError with the decision riding on it.
func refusalError(status int, raw []byte) *UpstreamError {
	unwrapped := unwrapQoderBody(raw)
	decision := classify.Decide(status, parseRefusal(unwrapped), "qoder", nil)
	if status == 400 && decision.ErrorClass != classify.ClassClientError {
		decision = classify.Decide(400, nil, "qoder", nil)
	}
	text := string(unwrapped)
	if decision.Code == "account_suspended" {
		if appeal := suspension(unwrapped); appeal != "" {
			if len(text) > 200 {
				text = text[:200]
			}
			return &UpstreamError{
				Status: decision.HTTPStatus, Code: decision.Code,
				Type: decision.ErrorType, Retryable: decision.Retryable,
				Message:  "qoder account suspended, appeal at " + appeal + " :: " + text,
				Decision: &decision,
			}
		}
	}
	if len(text) > 300 {
		text = text[:300]
	}
	return &UpstreamError{
		Status: decision.HTTPStatus, Code: decision.Code,
		Type: decision.ErrorType, Retryable: decision.Retryable,
		Message: text, Decision: &decision,
	}
}

// unwrapQoderBody digs the real message out of qoder's nested refusal
// envelopes (single and double JSON wrapping).
func unwrapQoderBody(raw []byte) []byte {
	text := strings.TrimSpace(string(raw))
	for i := 0; i < 2; i++ {
		var probe map[string]any
		if json.Unmarshal([]byte(text), &probe) != nil {
			break
		}
		if message, ok := probe["message"].(string); ok && message != "" {
			text = message
			continue
		}
		break
	}
	return []byte(text)
}

func parseRefusal(raw []byte) any {
	var value any
	_ = json.Unmarshal(raw, &value)
	return value
}

// suspension extracts the appeal URL from details[].metadata.
func suspension(raw []byte) string {
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	details, _ := doc["details"].([]any)
	for _, item := range details {
		row, _ := item.(map[string]any)
		if row == nil {
			continue
		}
		meta, _ := row["metadata"].(map[string]any)
		if meta != nil {
			if appeal, ok := meta["appeal"].(string); ok && appeal != "" {
				return appeal
			}
			if appeal, ok := meta["url"].(string); ok && appeal != "" {
				return appeal
			}
		}
	}
	return ""
}

// AuthFailure mirrors the legacy gate: a dead credential, not quota or a
// param problem.
func AuthFailure(status int, raw []byte) bool {
	decision := classify.Decide(status, parseRefusal(unwrapQoderBody(raw)), "qoder", nil)
	return decision.ErrorClass == classify.ClassAuthExpired
}
