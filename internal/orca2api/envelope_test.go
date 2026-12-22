// Package orca2api — the six legacy envelope cases, ported verbatim from
// test_orca_native.py lines 797-851.
package orca2api_test

import (
	"testing"

	"github.com/xincen0725/token-freedom/internal/orca2api"
)

// A code-0 AI-gateway envelope peels to its data.
func TestUnwrapAcceptsTheAIGatewayEnvelope(t *testing.T) {
	peeled := orca2api.UnwrapEnvelope(map[string]any{
		"code": 0, "data": map[string]any{"hello": 1}, "message": "OK",
		"error": nil, "tid": "x",
	})
	if !peeled.OK {
		t.Fatalf("ok = false (%v: %s)", peeled.Code, peeled.Message)
	}
	node, ok := peeled.Node.(map[string]any)
	if !ok || node["hello"] != 1 {
		t.Fatalf("node = %v", peeled.Node)
	}
}

// A refusal arrives with HTTP 200 and a non-zero code.
func TestUnwrapRejectsANonZeroAIGatewayCode(t *testing.T) {
	peeled := orca2api.UnwrapEnvelope(map[string]any{
		"code": 40001, "data": nil, "message": "无权限",
	})
	if peeled.OK {
		t.Fatal("ok = true for a refusal")
	}
	if peeled.Code != 40001 {
		t.Fatalf("code = %v, want 40001", peeled.Code)
	}
	if message, _ := peeled.Message, true; !containsText(message, "无权限") {
		t.Fatalf("message = %q", message)
	}
}

// The CGI wrapper peels to data.Response.
func TestUnwrapAcceptsTheCGIEnvelope(t *testing.T) {
	peeled := orca2api.UnwrapEnvelope(map[string]any{
		"data": map[string]any{"Response": map[string]any{"Used": 3}},
	})
	if !peeled.OK {
		t.Fatal("ok = false")
	}
	node, ok := peeled.Node.(map[string]any)
	if !ok || node["Used"] != 3 {
		t.Fatalf("node = %v", peeled.Node)
	}
}

// A CGI error node is reported with its own code and message.
func TestUnwrapReportsACGITErrorNode(t *testing.T) {
	peeled := orca2api.UnwrapEnvelope(map[string]any{
		"data": map[string]any{"Response": map[string]any{
			"Error": map[string]any{"Code": "AuthFailure", "Message": "bad"},
		}},
	})
	if peeled.OK {
		t.Fatal("ok = true for an error node")
	}
	if peeled.Code != "AuthFailure" {
		t.Fatalf("code = %v", peeled.Code)
	}
	if peeled.Message != "bad" {
		t.Fatalf("message = %q", peeled.Message)
	}
}

// A body with neither wrapper is still readable, not an error.
func TestUnwrapPassesThroughAnUnwrappedBody(t *testing.T) {
	peeled := orca2api.UnwrapEnvelope(map[string]any{"Used": 1})
	if !peeled.OK {
		t.Fatal("ok = false")
	}
	node, ok := peeled.Node.(map[string]any)
	if !ok || node["Used"] != 1 {
		t.Fatalf("node = %v", peeled.Node)
	}
}

// A non-object is refused rather than guessed at.
func TestUnwrapRefusesANonObject(t *testing.T) {
	if orca2api.UnwrapEnvelope([]any{1, 2}).OK {
		t.Fatal("ok = true for an array")
	}
}

func containsText(haystack, needle string) bool {
	for start := 0; start+len(needle) <= len(haystack); start++ {
		if haystack[start:start+len(needle)] == needle {
			return true
		}
	}
	return false
}
