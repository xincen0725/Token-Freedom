package tavily

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func intPtr(v int) *int { return &v }

// MaskKey matches legacy tavily_usage.mask (oracle 2026-12-31): >20 chars is
// first 12 + "..." + last 4, otherwise first 6 + "...".
func TestMaskKeyMatchesLegacy(t *testing.T) {
	cases := map[string]string{
		"tvly-" + strings.Repeat("a", 30): "tvly-aaaaaaa...aaaa",
		"abcdefghijklmnopqrstu":           "abcdefghijkl...rstu",
		"abcdefghijklmnopqrst":            "abcdef...",
		"tvly-xyz":                        "tvly-x...",
	}
	for key, want := range cases {
		if got := MaskKey(key); got != want {
			t.Errorf("MaskKey(%q) = %q, want %q", key, got, want)
		}
	}
}

// KeyReading.Remaining / AsDict mirror the oracle: nil unless both usage and
// limit are numbers, floored at zero, and the JSON dict carries all fifteen
// fields with nulls intact.
func TestKeyReadingRemainingAndAsDict(t *testing.T) {
	reading := KeyReading{Masked: "m", Ok: true, Usage: intPtr(10), Limit: intPtr(100),
		SearchUsage: intPtr(3), CrawlUsage: intPtr(1), Plan: "Researcher",
		PlanUsage: intPtr(5), PlanLimit: intPtr(50), PaygoLimit: intPtr(0)}
	if got := reading.Remaining(); got == nil || *got != 90 {
		t.Fatalf("remaining = %v, want 90", got)
	}
	dict := reading.AsDict()
	want := map[string]any{
		"masked": "m", "ok": true, "error": "", "usage": 10, "limit": 100, "remaining": 90,
		"search_usage": 3, "crawl_usage": 1, "extract_usage": nil, "map_usage": nil,
		"research_usage": nil, "plan": "Researcher", "plan_usage": 5, "plan_limit": 50,
		"paygo_limit": 0,
	}
	if len(dict) != 15 {
		t.Errorf("AsDict has %d keys, want 15", len(dict))
	}
	for key, expected := range want {
		if !reflect.DeepEqual(dict[key], expected) {
			t.Errorf("AsDict[%q] = %#v, want %#v", key, dict[key], expected)
		}
	}
	missing := KeyReading{Masked: "m2"}
	if missing.Remaining() != nil || missing.AsDict()["usage"] != nil || missing.AsDict()["remaining"] != nil {
		t.Errorf("missing figures must stay nil: %#v", missing.AsDict())
	}
	negative := KeyReading{Masked: "m3", Ok: true, Usage: intPtr(200), Limit: intPtr(100)}
	if got := negative.Remaining(); got == nil || *got != 0 {
		t.Errorf("remaining floor = %v, want 0", got)
	}
}

// fakeUsageServer answers GET /usage per the bearer token, reproducing every
// branch of legacy read_one.
func fakeUsageServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/usage" || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		switch token {
		case "good":
			_, _ = w.Write([]byte(`{"key":{"usage":12,"limit":1000,"search_usage":10,"crawl_usage":1,"extract_usage":0.0,"map_usage":null,"research_usage":true,"extra":9},"account":{"current_plan":"Researcher","plan_usage":12,"plan_limit":1000,"paygo_limit":null,"other":1}}`))
		case "noplan":
			_, _ = w.Write([]byte(`{"key":{"usage":"5","limit":1000},"account":{"current_plan":""}}`))
		case "badkey":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{}`))
		case "boom":
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{}`))
		case "nonjson":
			_, _ = w.Write([]byte(`<html>`))
		case "notdict":
			_, _ = w.Write([]byte(`[1,2]`))
		case "nokey":
			_, _ = w.Write([]byte(`{"account":{}}`))
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	}))
}

func withUsageURL(t *testing.T, url string) {
	t.Helper()
	previous := UsageURL
	UsageURL = url
	t.Cleanup(func() { UsageURL = previous })
}

// ReadAll keeps key order and maps each upstream condition onto the legacy
// reading: numbers only, nulls intact, exact error wording.
func TestReadAllMatchesLegacyReadings(t *testing.T) {
	isolateEnv(t)
	server := fakeUsageServer(t)
	defer server.Close()
	withUsageURL(t, server.URL+"/usage")

	keys := []string{"good", "noplan", "badkey", "boom", "nonjson", "notdict", "nokey"}
	readings := ReadAll(keys)
	if len(readings) != len(keys) {
		t.Fatalf("readings = %d, want %d", len(readings), len(keys))
	}
	wantGood := map[string]any{
		"masked": MaskKey("good"), "ok": true, "error": "", "usage": 12, "limit": 1000, "remaining": 988,
		"search_usage": 10, "crawl_usage": 1, "extract_usage": 0, "map_usage": nil,
		"research_usage": 1, "plan": "Researcher", "plan_usage": 12, "plan_limit": 1000, "paygo_limit": nil,
	}
	if dict := readings[0].AsDict(); !reflect.DeepEqual(dict, wantGood) {
		t.Errorf("good reading = %#v", dict)
	}
	wantNoplan := map[string]any{
		"masked": MaskKey("noplan"), "ok": true, "error": "", "usage": nil, "limit": 1000, "remaining": nil,
		"search_usage": nil, "crawl_usage": nil, "extract_usage": nil, "map_usage": nil,
		"research_usage": nil, "plan": "", "plan_usage": nil, "plan_limit": nil, "paygo_limit": nil,
	}
	if dict := readings[1].AsDict(); !reflect.DeepEqual(dict, wantNoplan) {
		t.Errorf("noplan reading = %#v", dict)
	}
	wantErrors := map[string]string{
		"badkey": "401 无效或已撤销", "boom": "HTTP 503", "nonjson": "返回不是 JSON",
		"notdict": "返回结构不认识", "nokey": "返回里没有 key 段",
	}
	for index, key := range keys[2:] {
		reading := readings[index+2]
		if reading.Ok || reading.Error != wantErrors[key] {
			t.Errorf("%s: ok=%v error=%q, want false/%q", key, reading.Ok, reading.Error, wantErrors[key])
		}
		if reading.Masked != MaskKey(key) {
			t.Errorf("%s masked = %q", key, reading.Masked)
		}
		if reading.Remaining() != nil || reading.Usage != nil || reading.Limit != nil || reading.Plan != "" {
			t.Errorf("%s failed reading must carry no figures: %#v", key, reading.AsDict())
		}
	}
	// Empty input is an empty list, never null.
	empty := ReadAll(nil)
	if empty == nil || len(empty) != 0 {
		t.Fatalf("ReadAll(nil) = %#v", empty)
	}
	if raw, _ := json.Marshal(empty); string(raw) != "[]" {
		t.Fatalf("empty readings marshal = %s", raw)
	}
}

func TestReadOneNetworkFailureIsReportedNotRaised(t *testing.T) {
	isolateEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := server.URL
	server.Close()
	withUsageURL(t, url+"/usage")
	reading := ReadOne(http.DefaultClient, "whatever-key")
	if reading.Ok || !strings.HasPrefix(reading.Error, "网络失败：") || reading.Error == "网络失败：" {
		t.Fatalf("network failure reading = %#v", reading)
	}
	if reading.Masked != MaskKey("whatever-key") {
		t.Fatalf("masked = %q", reading.Masked)
	}
}

// LoadNotes is display-only: trimmed, capped at 120 characters, blank notes
// and non-object shapes dropped.
func TestLoadNotesMatchesLegacy(t *testing.T) {
	isolateEnv(t)
	path := KeyFile()
	os.WriteFile(path, []byte(`{"api_keys":["k1","k2"],"notes":{"k1":"  my note  ","k2":"  ","k3":"orphan","k4":"`+strings.Repeat("x", 130)+`"}}`), 0o644)
	notes := LoadNotes()
	if len(notes) != 3 {
		t.Fatalf("notes = %#v", notes)
	}
	if notes["k1"] != "my note" || notes["k3"] != "orphan" || len([]rune(notes["k4"])) != 120 {
		t.Errorf("notes content = %#v", notes)
	}
	if _, found := notes["k2"]; found {
		t.Error("blank note kept")
	}
	os.WriteFile(path, []byte(`{"api_keys":["k1"],"notes":["a"]}`), 0o644)
	if got := LoadNotes(); len(got) != 0 {
		t.Errorf("non-dict notes = %#v", got)
	}
	os.WriteFile(path, []byte(`not json`), 0o644)
	if got := LoadNotes(); len(got) != 0 {
		t.Errorf("bad json notes = %#v", got)
	}
	if got := LoadNotes(); got == nil {
		t.Error("LoadNotes must never return nil")
	}
	_ = filepath.Join
}
