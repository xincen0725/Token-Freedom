package vibe_test

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/vibe"
)

func TestGreedySamplingSendsTopPOneNotCallerValue(t *testing.T) {
	request := requestFixture()
	zero, top := 0.0, 0.9
	request.Temperature = &zero
	request.TopP = &top
	body := vibe.BuildBody(request, nil)
	if body["temperature"] != 0.0 {
		t.Fatalf("temperature = %#v, want 0", body["temperature"])
	}
	if body["top_p"] != 1.0 {
		t.Fatalf("greedy top_p = %#v, want 1.0", body["top_p"])
	}

	request = requestFixture()
	warm := 0.7
	request.Temperature = &warm
	request.TopP = &top
	body = vibe.BuildBody(request, nil)
	if body["top_p"] != 0.9 {
		t.Fatalf("non-greedy top_p = %#v, want caller value 0.9", body["top_p"])
	}

	// Omitting top_p entirely stays omitting it (legacy only rewrites when
	// the caller supplied one).
	request = requestFixture()
	request.Temperature = &zero
	body = vibe.BuildBody(request, nil)
	if _, present := body["top_p"]; present {
		t.Fatalf("top_p invented for absent caller value: %#v", body["top_p"])
	}
}

func TestA400IsANonRetryableRequestErrorNotA502(t *testing.T) {
	got := vibe.ClassifyError(400, map[string]any{
		"code":    3054,
		"message": "top_p must be 1 for greedy sampling",
	}, nil)
	if got.Kind != "invalid_request" || got.StatusCode != 400 || got.Code != "invalid_request" || got.ErrorType != "invalid_request_error" {
		t.Fatalf("classification = %+v", got)
	}
	if got.Retryable {
		t.Fatal("400 must not be retryable")
	}
	if !strings.Contains(got.Message, "请求参数无效") || !strings.Contains(got.Message, "top_p must be 1 for greedy sampling") {
		t.Fatalf("message = %q", got.Message)
	}
}
