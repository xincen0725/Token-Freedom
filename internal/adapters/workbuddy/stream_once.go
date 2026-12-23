// Package workbuddy — P8 stream-once slice: one attempt on one account
// (legacy providers/workbuddy_native.py _stream_once lines 3424-3506 and
// _channel_blocked 4132-4142).
//
// One attempt means: build the body, send it with the account's desktop
// header set, and turn the reply into canonical events or a classified
// failure. The branches are the measured ones:
//
//   - 401 is not an ApiError: it is the credential having expired, which the
//     caller answers with one refresh and one retry (_TokenExpired);
//   - 400/403 carrying code 11128 (11-128) is a channel rejection, answered
//     with a system-prompt rewrite, never by rotating accounts
//     (_ChannelBlocked);
//   - everything else >= 400 goes through UpstreamErrorOf;
//   - a timeout names its phase and read budget (str() of the httpx
//     exception is empty, so the class name is the only evidence);
//   - a dropped connection is its own code (upstream_disconnected), never
//     folded into upstream_timeout: a dropped connection never ran the
//     request, so retrying is free, while a timeout may mean the model is
//     already generating.
package workbuddy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/classify"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// DefaultTimeout is the legacy DEFAULT_TIMEOUT read budget (seconds).
const DefaultTimeout = 300.0

// ChatResponse is one buffered upstream answer on the chat edge.
type ChatResponse struct {
	StatusCode int
	Headers    map[string]string
	Body       []byte
}

// ChatTransport is the HTTP seam: one round trip, byte bodies in and out.
type ChatTransport interface {
	Do(method, url string, headers map[string]string, body []byte) (*ChatResponse, error)
}

// HTTPChatTransport is the production round trip.
type HTTPChatTransport struct {
	Timeout time.Duration
	Client  *http.Client
}

func (t *HTTPChatTransport) client() *http.Client {
	if t.Client != nil {
		return t.Client
	}
	return &http.Client{Timeout: t.Timeout}
}

// Do sends one request and buffers the answer.
func (t *HTTPChatTransport) Do(method, url string, headers map[string]string, body []byte) (*ChatResponse, error) {
	var reader io.Reader
	if body != nil {
		reader = strings.NewReader(string(body))
	}
	request, err := http.NewRequest(method, url, reader)
	if err != nil {
		return nil, err
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	raw, err := t.client().Do(request)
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
	return &ChatResponse{StatusCode: raw.StatusCode, Headers: flat, Body: payload}, nil
}

// StreamOnceError is what one attempt can fail with.
type StreamOnceError struct {
	// Code is the ApiError code ("upstream_timeout", "upstream_disconnected",
	// "channel_blocked", "auth_expired" or the classified code).
	Code     string
	Message  string
	Status   int
	Decision *classify.FailureDecision
	// RetryAfter is the upstream's stated wait when it gave one.
	RetryAfter *float64
	// ResetAt is the instant the model window reopens (0 when none).
	ResetAt float64
	// TokenExpired marks the 401 branch: refresh once and retry.
	TokenExpired bool
	// ChannelBlocked marks the 400/403 + 11128 branch: rewrite the system
	// prompt, never rotate accounts.
	ChannelBlocked bool
}

func (e *StreamOnceError) Error() string { return e.Message }

// IsChannelBlocked reports whether this failed response is a channel
// rejection (11-128). Legacy _channel_blocked lines 4132-4142.
func IsChannelBlocked(status int, body string) bool {
	if status != 400 && status != 403 {
		return false
	}
	var payload any
	if json.Unmarshal([]byte(body), &payload) != nil {
		return strings.Contains(body, "11128") || strings.Contains(body, "11-128")
	}
	object, isObject := payload.(map[string]any)
	if !isObject {
		return false
	}
	return IsChannelBlock(status, object["code"])
}

// TimeoutPhase names the phase a timeout came from: connect / read / write /
// pool / unknown. Legacy errors.timeout_phase.
func TimeoutPhase(err error) string {
	if err == nil {
		return "unknown"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		text := strings.ToLower(err.Error())
		switch {
		case strings.Contains(text, "dial") || strings.Contains(text, "connect"):
			return "connect"
		case strings.Contains(text, "write"):
			return "write"
		case strings.Contains(text, "pool"):
			return "pool"
		default:
			return "read"
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "read"
	}
	return "unknown"
}

// TimeoutMessage is one line that names the platform, the phase and the
// limit that fired (legacy errors.timeout_message).
func TimeoutMessage(platform string, phase string, budget float64, typeName string) string {
	where := ""
	if budget > 0 {
		where = ", read budget " + strconv.FormatFloat(budget, 'g', -1, 64) + "s"
	}
	return platform + " upstream timed out (" + phase + where + "): " + typeName
}

// DescribeMessage is a message that is never empty (legacy errors.describe):
// str() of the transport error is often empty, so the class name is the
// floor.
func DescribeMessage(err error) string {
	if err == nil {
		return ""
	}
	text := strings.TrimSpace(err.Error())
	typeName := typeNameOf(err)
	if text != "" {
		return typeName + ": " + text
	}
	return typeName
}

func typeNameOf(err error) string {
	text := err.Error()
	if index := strings.LastIndex(text, ":"); index > 0 {
		text = text[:index]
	}
	if text != "" && !strings.Contains(text, " ") {
		return text
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "TimeoutException"
	}
	return "TransportError"
}

// StreamOnceOptions carry the per-attempt inputs.
type StreamOnceOptions struct {
	Body BodyOptions
	// TimeoutBudget is the read budget in seconds (0 reads as DefaultTimeout).
	TimeoutBudget float64
	// Headers overrides the whole header set (tests); nil builds the desktop
	// set from the account.
	Headers map[string]string
	// Now is the wall clock for the quota window stamps; nil uses time.Now.
	Now func() float64
	// Platform names the platform in the timeout message ("workbuddy").
	Platform string
	// ProviderID names the provider in the 11-128 capture dump.
	ProviderID string
}

// StreamOnce performs one attempt on one account and returns the canonical
// events the reply produced.
//
// A 401 becomes a *StreamOnceError with TokenExpired; a 400/403 channel
// rejection becomes one with ChannelBlocked; any other >= 400 carries the
// classified decision. A transport failure becomes upstream_timeout or
// upstream_disconnected, never a raw error.
func StreamOnce(
	request contracts.CanonicalRequest,
	account *AccountFields,
	opts StreamOnceOptions,
	transport ChatTransport,
) ([]contracts.CanonicalEvent, *StreamOnceError) {
	if transport == nil {
		transport = &HTTPChatTransport{Timeout: time.Duration(DefaultTimeout * float64(time.Second))}
	}
	now := opts.Now
	if now == nil {
		now = func() float64 { return float64(time.Now().UnixNano()) / 1e9 }
	}
	body, bodyErr := BuildBody(request, opts.Body)
	if bodyErr != nil {
		if refusal, ok := bodyErr.(*BodyError); ok {
			// A body the upstream would reject anyway: surface as a 400
			// client error, not as a transport failure.
			decision := classify.FailureDecision{
				ErrorClass:    classify.ClassClientError,
				HTTPStatus:    400,
				Code:          refusal.Code,
				ErrorType:     "invalid_request_error",
				Retryable:     false,
				ContractError: true,
				Action:        classify.ActionNone,
			}
			return nil, &StreamOnceError{
				Code: refusal.Code, Message: refusal.Message, Status: 400, Decision: &decision,
			}
		}
		return nil, &StreamOnceError{Code: "invalid_request", Message: bodyErr.Error(), Status: 400}
	}
	rawBody, marshalErr := json.Marshal(body)
	if marshalErr != nil {
		return nil, &StreamOnceError{Code: "invalid_request", Message: marshalErr.Error(), Status: 400}
	}
	headers := opts.Headers
	if headers == nil {
		headers = Headers(Account{
			UID: account.UID, AccessToken: account.AccessToken,
			Domain: account.Domain, Realm: account.Realm, Enabled: account.Enabled,
		}, request.SessionKey())
	}
	url := "https://" + account.Domain + CHATPath
	response, transportErr := transport.Do("POST", url, headers, rawBody)
	if transportErr != nil {
		platform := opts.Platform
		if platform == "" {
			platform = "workbuddy"
		}
		if isTimeoutError(transportErr) {
			budget := opts.TimeoutBudget
			if budget <= 0 {
				budget = DefaultTimeout
			}
			decision := classify.DecisionForCode("upstream_timeout")
			return nil, &StreamOnceError{
				Code:    "upstream_timeout",
				Message: TimeoutMessage(platform, TimeoutPhase(transportErr), budget, typeNameOf(transportErr)),
				Status:  504, Decision: decision,
			}
		}
		decision := classify.DecisionForCode("upstream_disconnected")
		return nil, &StreamOnceError{
			Code: "upstream_disconnected",
			Message: "workbuddy 连接被上游中断: " + DescribeMessage(transportErr) +
				"（连接失败同样记此码: " + "ConnectError" + "）",
			Status: 502, Decision: decision,
		}
	}
	if response.StatusCode == 401 {
		text := string(response.Body)
		if len(text) > 400 {
			text = text[:400]
		}
		return nil, &StreamOnceError{
			Code: "auth_expired", Message: text, Status: 401, TokenExpired: true,
			Decision: classify.DecisionForCode("auth_expired"),
		}
	}
	if response.StatusCode >= 400 {
		message := string(response.Body)
		if IsChannelBlocked(response.StatusCode, message) {
			excerpt := message
			if len(excerpt) > 800 {
				excerpt = excerpt[:800]
			}
			providerID := opts.ProviderID
			if providerID == "" {
				providerID = "workbuddy"
			}
			captureBlock(providerID, account, request, body, headers, response.StatusCode, message, opts.Body.Stage)
			return nil, &StreamOnceError{
				Code: "channel_blocked", Message: excerpt, Status: response.StatusCode,
				ChannelBlocked: true,
			}
		}
		var retryAfter *float64
		for name, value := range response.Headers {
			if strings.EqualFold(name, "Retry-After") {
				if parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64); err == nil {
					retryAfter = &parsed
				}
			}
		}
		upstream := UpstreamErrorOf(response.StatusCode, response.Body, retryAfter, now())
		return nil, &StreamOnceError{
			Code: upstream.Code, Message: upstream.Message, Status: response.StatusCode,
			Decision: &upstream.Decision, RetryAfter: upstream.RetryAfter, ResetAt: upstream.ResetAt,
		}
	}
	return SseEvents(splitLines(string(response.Body)), account, request.Model, now()), nil
}

func isTimeoutError(err error) bool {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "timeout") || strings.Contains(text, "deadline exceeded")
}

func splitLines(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	return strings.Split(text, "\n")
}
