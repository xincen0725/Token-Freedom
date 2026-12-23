// Package workbuddy — P8 stream-once tests. The dropped-connection,
// timeout and connect-error cases port test_workbuddy_native.py lines
// 1085-1166; the 401, channel-block and status-mapping cases cover the rest
// of _stream_once.
package workbuddy_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/core/classify"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

type roundTripFunc func(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error)

func (f roundTripFunc) Do(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error) {
	return f(method, url, headers, body)
}

func chatAccount() *workbuddy.AccountFields {
	return &workbuddy.AccountFields{
		UID: "acct", Domain: "www.workbuddy.ai", Realm: "intl", AccessToken: "tok",
		Enabled: true, ModelQuota: map[string]map[string]any{},
	}
}

func streamOnceOpts() workbuddy.StreamOnceOptions {
	return workbuddy.StreamOnceOptions{
		Body:     workbuddy.BodyOptions{CatalogEntry: deepseekEntry()},
		Platform: "workbuddy",
	}
}

func sseBody() []byte {
	return []byte("data: {\"choices\":[{\"delta\":{\"content\":\"你\"}}]}\ndata: {\"choices\":[{\"delta\":{\"content\":\"好\"},\"finish_reason\":\"stop\"}]}\ndata: [DONE]\n")
}

// A 200 SSE reply decodes into canonical events.
func TestStreamOnceDecodesASuccessfulSSE(t *testing.T) {
	transport := roundTripFunc(func(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error) {
		if method != "POST" || !strings.HasSuffix(url, workbuddy.CHATPath) {
			t.Fatalf("request = %s %s", method, url)
		}
		if headers["Authorization"] != "Bearer tok" {
			t.Fatalf("authorization = %q", headers["Authorization"])
		}
		return &workbuddy.ChatResponse{StatusCode: 200, Body: sseBody()}, nil
	})
	events, err := workbuddy.StreamOnce(bodyRequest(), chatAccount(), streamOnceOpts(), transport)
	if err != nil {
		t.Fatalf("StreamOnce: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("events = %d, want 3 (text, text, done)", len(events))
	}
	if events[len(events)-1].FinishReason != "stop" {
		t.Fatalf("finish = %q", events[len(events)-1].FinishReason)
	}
}

// A 401 is a credential expiry, not an ApiError: the caller refreshes once.
func TestStreamOnce401MarksTokenExpired(t *testing.T) {
	transport := roundTripFunc(func(string, string, map[string]string, []byte) (*workbuddy.ChatResponse, error) {
		return &workbuddy.ChatResponse{StatusCode: 401, Body: []byte(`{"message":"token expired"}`)}, nil
	})
	_, err := workbuddy.StreamOnce(bodyRequest(), chatAccount(), streamOnceOpts(), transport)
	if err == nil {
		t.Fatal("a 401 was accepted")
	}
	if !err.TokenExpired {
		t.Fatalf("err = %+v, want TokenExpired", err)
	}
	if err.Code != "auth_expired" {
		t.Fatalf("code = %q", err.Code)
	}
	if err.Status != 401 {
		t.Fatalf("status = %d", err.Status)
	}
}

// A 400/403 carrying 11128 is a channel block (system prompt rewrite, never
// account rotation).
func TestStreamOnceChannelBlockIsFlagged(t *testing.T) {
	transport := roundTripFunc(func(string, string, map[string]string, []byte) (*workbuddy.ChatResponse, error) {
		return &workbuddy.ChatResponse{StatusCode: 400, Body: []byte(`{"code":11128,"message":"This call failed channel verification"}`)}, nil
	})
	_, err := workbuddy.StreamOnce(bodyRequest(), chatAccount(), streamOnceOpts(), transport)
	if err == nil {
		t.Fatal("a channel block was accepted")
	}
	if !err.ChannelBlocked || err.Code != "channel_blocked" {
		t.Fatalf("err = %+v", err)
	}
	// The same body without a code but containing "11-128" also trips it.
	if !workbuddy.IsChannelBlocked(403, "channel 11-128 refused") {
		t.Fatal("11-128 on 403 not a channel block")
	}
	if workbuddy.IsChannelBlocked(500, `{"code":11128}`) {
		t.Fatal("500/11128 treated as a channel block")
	}
	if workbuddy.IsChannelBlocked(400, `{"code":10015}`) {
		t.Fatal("400/10015 treated as a channel block")
	}
}

// A 429 with code 6004 maps to the model-daily-limit decision.
func TestStreamOnceMapsA429BusinessCode(t *testing.T) {
	transport := roundTripFunc(func(string, string, map[string]string, []byte) (*workbuddy.ChatResponse, error) {
		return &workbuddy.ChatResponse{
			StatusCode: 429,
			Body:       []byte(`{"data":{"code":6004,"msg":"model daily limit","resetAt":1899999999}}`),
			Headers:    map[string]string{"Retry-After": "12"},
		}, nil
	})
	_, err := workbuddy.StreamOnce(bodyRequest(), chatAccount(), streamOnceOpts(), transport)
	if err == nil {
		t.Fatal("a 429 was accepted")
	}
	if err.Status != 429 || err.Code != "model_daily_limit" {
		t.Fatalf("err = %+v", err)
	}
	if err.RetryAfter == nil || *err.RetryAfter != 12 {
		t.Fatalf("retry_after = %v, want 12", err.RetryAfter)
	}
	if err.ResetAt != 1899999999 {
		t.Fatalf("reset_at = %v", err.ResetAt)
	}
	if err.Decision == nil || err.Decision.Action != classify.ActionQuotaReset {
		t.Fatalf("decision = %+v", err.Decision)
	}
}

// A dropped connection names its cause and is its own code.
func TestStreamOnceDroppedConnectionNamesTheCause(t *testing.T) {
	transport := roundTripFunc(func(string, string, map[string]string, []byte) (*workbuddy.ChatResponse, error) {
		return nil, errors.New("RemoteProtocolError: Server disconnected without sending a response.")
	})
	_, err := workbuddy.StreamOnce(bodyRequest(), chatAccount(), streamOnceOpts(), transport)
	if err == nil {
		t.Fatal("a dropped connection was accepted")
	}
	if err.Code != "upstream_disconnected" {
		t.Fatalf("code = %q, want upstream_disconnected", err.Code)
	}
	if !strings.Contains(err.Message, "RemoteProtocolError") {
		t.Fatalf("message = %q", err.Message)
	}
	if !strings.Contains(err.Message, "中断") {
		t.Fatalf("message = %q, want 中断", err.Message)
	}
	if err.Status != 502 {
		t.Fatalf("status = %d, want 502", err.Status)
	}
	if err.Decision == nil || !err.Decision.Retryable {
		t.Fatalf("decision = %+v, want retryable", err.Decision)
	}
}

// A dropped connection and a timeout are both retryable but not the same
// code (a timeout may mean the model is already generating).
func TestStreamOnceTimeoutIsNotConfusedWithADroppedConnection(t *testing.T) {
	dropped := classify.DecisionForCode("upstream_disconnected")
	timedOut := classify.DecisionForCode("upstream_timeout")
	if dropped == nil || !dropped.Retryable {
		t.Fatalf("dropped = %+v", dropped)
	}
	if timedOut == nil || !timedOut.Retryable {
		t.Fatalf("timed_out = %+v", timedOut)
	}
	if dropped.ErrorClass != timedOut.ErrorClass {
		t.Fatalf("classes differ: %q vs %q", dropped.ErrorClass, timedOut.ErrorClass)
	}
	transport := roundTripFunc(func(string, string, map[string]string, []byte) (*workbuddy.ChatResponse, error) {
		return nil, timeoutError{}
	})
	_, err := workbuddy.StreamOnce(bodyRequest(), chatAccount(), workbuddy.StreamOnceOptions{
		Body: workbuddy.BodyOptions{CatalogEntry: deepseekEntry()}, TimeoutBudget: 120,
	}, transport)
	if err == nil || err.Code != "upstream_timeout" {
		t.Fatalf("err = %+v, want upstream_timeout", err)
	}
	if !strings.Contains(err.Message, "workbuddy upstream timed out") ||
		!strings.Contains(err.Message, "read budget 120s") {
		t.Fatalf("message = %q", err.Message)
	}
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "ReadTimeout: context deadline exceeded" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

// A connect error is reported, not raised raw.
func TestStreamOnceConnectErrorIsReported(t *testing.T) {
	transport := roundTripFunc(func(string, string, map[string]string, []byte) (*workbuddy.ChatResponse, error) {
		return nil, errors.New("ConnectError: socks bridge refused the dial")
	})
	_, err := workbuddy.StreamOnce(bodyRequest(), chatAccount(), streamOnceOpts(), transport)
	if err == nil {
		t.Fatal("a connect error was accepted")
	}
	if err.Code != "upstream_disconnected" {
		t.Fatalf("code = %q", err.Code)
	}
	if !strings.Contains(err.Message, "ConnectError") {
		t.Fatalf("message = %q, want the class name", err.Message)
	}
}

// A body refusal (oversized prompt) surfaces as a 400 client error, not as a
// transport failure.
func TestStreamOnceBodyRefusalIsA400(t *testing.T) {
	huge := strings.Repeat("字", 1_800_000)
	request := bodyRequest()
	request.Messages = []contracts.Message{textMessage(contracts.RoleUser, huge)}
	_, err := workbuddy.StreamOnce(request, chatAccount(), streamOnceOpts(), roundTripFunc(
		func(string, string, map[string]string, []byte) (*workbuddy.ChatResponse, error) {
			t.Fatal("the transport ran for a refused body")
			return nil, nil
		}))
	if err == nil {
		t.Fatal("the oversized prompt was accepted")
	}
	if err.Code != "context_too_long" || err.Status != 400 {
		t.Fatalf("err = %+v", err)
	}
	if err.Decision == nil || err.Decision.ErrorClass != classify.ClassClientError || err.Decision.Retryable {
		t.Fatalf("decision = %+v", err.Decision)
	}
}

// A 400 with a non-channel code goes through the classifier (never cools).
func TestStreamOnce400NeverCools(t *testing.T) {
	transport := roundTripFunc(func(string, string, map[string]string, []byte) (*workbuddy.ChatResponse, error) {
		return &workbuddy.ChatResponse{StatusCode: 400, Body: []byte(`{"code":11133,"msg":"Invalid request parameters"}`)}, nil
	})
	_, err := workbuddy.StreamOnce(bodyRequest(), chatAccount(), streamOnceOpts(), transport)
	if err == nil {
		t.Fatal("a 400 was accepted")
	}
	if err.Status != 400 || err.Code != "invalid_request" {
		t.Fatalf("err = %+v", err)
	}
	if err.Decision == nil || err.Decision.Action != classify.ActionNone || err.Decision.Retryable {
		t.Fatalf("decision = %+v", err.Decision)
	}
}

// Timeout phases map from the error text.
func TestTimeoutPhases(t *testing.T) {
	if phase := workbuddy.TimeoutPhase(nil); phase != "unknown" {
		t.Fatalf("nil phase = %q", phase)
	}
	if phase := workbuddy.TimeoutPhase(timeoutError{}); phase != "read" {
		t.Fatalf("read phase = %q", phase)
	}
	if phase := workbuddy.TimeoutPhase(errors.New("write: broken pipe")); phase != "unknown" {
		t.Fatalf("non-timeout phase = %q", phase)
	}
}
