package search

import "testing"

func TestCapContentRunesAndZeroLimit(t *testing.T) {
	text := "中文内容"
	if got, truncated := CapContent(text, 2); got != "中文" || !truncated {
		t.Fatalf("CapContent = %q, %v", got, truncated)
	}
	if got, truncated := CapContent(text, 10); got != text || truncated {
		t.Fatalf("CapContent under limit = %q, %v", got, truncated)
	}
	if got, truncated := CapContent(text, 0); got != text || truncated {
		t.Fatalf("CapContent zero limit = %q, %v", got, truncated)
	}
}

func TestNewResponseShape(t *testing.T) {
	response := NewResponse()
	if response.Object != ObjectSearch || response.Results == nil || len(response.Results) != 0 {
		t.Fatalf("response = %+v", response)
	}
}
