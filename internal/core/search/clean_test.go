package search

import (
	"reflect"
	"testing"
)

func TestCleanSynthesisMatchesLegacyOracle(t *testing.T) {
	cases := []struct{ in, want string }{
		{`<selected-refs>[1] <search-ref title="A" url="https://a.com"></search-ref></selected-refs>答案正文 https://bare.com/x。`, `答案正文 https://bare.com/x。`},
		{"前言\n<selected-refs title=\"t\">a</selected-refs>\n正文\n<selected-refs>\n- [1] b\n</selected-refs>尾巴", "前言\n\n正文\n尾巴"},
		{`<selected-refs><search-ref>1</search-ref></selected-refs>`, ``},
		{`<search-ref title="x" url="https://x.com"></search-ref> 直接正文`, `<search-ref title="x" url="https://x.com"></search-ref> 直接正文`},
	}
	for _, c := range cases {
		if got := CleanSynthesis(c.in); got != c.want {
			t.Errorf("CleanSynthesis(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestExtractSourcesMatchesLegacyOracle(t *testing.T) {
	got := ExtractSources(`参考 [链接](https://example.com/a_(b)) 与 https://example.com/a_(b) 和 https://other.org/p。以及 https://dup.com 重复 https://dup.com`)
	want := []map[string]string{
		{"url": "https://example.com/a_(b)", "title": "链接"},
		{"url": "https://example.com/a"},
		{"url": "https://other.org/p"},
		{"url": "https://dup.com"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ExtractSources = %v, want %v", got, want)
	}
}

func TestSSEFramesAndParse(t *testing.T) {
	frames := SSEFrames([][]byte{[]byte("event: message\ndata: {\"a\":"), []byte("1}\n\ndata: tail")})
	if len(frames) != 2 {
		t.Fatalf("frames = %v", frames)
	}
	ev, data := ParseSSEFrame(frames[0])
	if ev != "message" || data != `{"a":1}` {
		t.Fatalf("frame0 = %q %q", ev, data)
	}
	_, tail := ParseSSEFrame(frames[1])
	if tail != "tail" {
		t.Fatalf("tail = %q", tail)
	}
	if pos, n, found := FindFrameSeparator("a\r\nb\n\nc"); !found || pos != 4 || n != 2 {
		t.Fatalf("separator = %d %d %v", pos, n, found)
	}
}
