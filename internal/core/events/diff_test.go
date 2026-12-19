// Package events_test replays the module7 legacy reference sets generated
// from providers/client.py (`fixtures/module7_expected_*.json`, local-only).
package events_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/events"
)

func TestDiffHumanWaitAgainstLegacy(t *testing.T) {
	fixture := fixturePath("module7_expected_human_wait.json")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Skipf("local-only fixture absent: %v", err)
	}
	var cases []struct {
		Input  float64 `json:"input"`
		Output string  `json:"output"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("fixture decode: %v", err)
	}
	for _, c := range cases {
		if got := events.HumanWait(c.Input); got != c.Output {
			t.Errorf("HumanWait(%v) = %q, legacy %q", c.Input, got, c.Output)
		}
	}
}

func TestDiffMessagesRetryAndURLsAgainstLegacy(t *testing.T) {
	fixture := fixturePath("module7_expected_upstream.json")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Skipf("local-only fixture absent: %v", err)
	}
	var payload struct {
		Messages []struct {
			Input  string `json:"input"`
			Output string `json:"output"`
		} `json:"messages"`
		RetryAfter []struct {
			Input  map[string]string `json:"input"`
			Output *float64          `json:"output"`
		} `json:"retry_after"`
		URLs []struct {
			Kind   string `json:"kind"`
			Base   string `json:"base"`
			Path   string `json:"path"`
			Output string `json:"output"`
		} `json:"urls"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("fixture decode: %v", err)
	}
	for _, c := range payload.Messages {
		if got := events.UpstreamMessage([]byte(c.Input)); got != c.Output {
			t.Errorf("UpstreamMessage(%q) = %q, legacy %q", c.Input, got, c.Output)
		}
	}
	for _, c := range payload.RetryAfter {
		got := events.RetryAfterSeconds(c.Input)
		switch {
		case c.Output == nil && got != nil:
			t.Errorf("RetryAfterSeconds(%v) = %v, legacy nil", c.Input, *got)
		case c.Output != nil && (got == nil || *got != *c.Output):
			t.Errorf("RetryAfterSeconds(%v) = %v, legacy %v", c.Input, got, *c.Output)
		}
	}
	for _, c := range payload.URLs {
		var got string
		switch c.Kind {
		case "join":
			got = events.JoinURL(c.Base, c.Path)
		case "origin":
			got = events.OriginURL(c.Base)
		default:
			t.Fatalf("unknown url kind %q", c.Kind)
		}
		if got != c.Output {
			t.Errorf("%s(%s, %s) = %q, legacy %q", c.Kind, c.Base, c.Path, got, c.Output)
		}
	}
	if got := events.JoinURL("http://x/v1", "/v1/"); got != "http://x/v1/" {
		t.Errorf("bare prefix join = %q", got)
	}
}

func fixturePath(name string) string {
	return filepath.Join(repoRoot(), "fixtures", name)
}

func repoRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		return "."
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "."
		}
		dir = parent
	}
}
