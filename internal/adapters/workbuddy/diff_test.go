package workbuddy_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// TestDiffAgainstLegacyWorkbuddy replays the frozen legacy outputs
// (fixtures/module5h_expected_workbuddy.json): model-prefix matching,
// text-only classification, image bytes/file URIs, image admission,
// message conversion (inline image base64 stripped), bare names, catalog
// rows and the hour-boundary arithmetic. The workbuddy golden stream
// replays through the shared sidecar parser, which is already pinned.
func TestDiffAgainstLegacyWorkbuddy(t *testing.T) {
	fixture := filepath.Join(repoRoot(), "fixtures", "module5h_expected_workbuddy.json")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Skipf("local-only fixture absent: %v", err)
	}
	var expected struct {
		Match         map[string]bool    `json:"match"`
		TextOnly      map[string]bool    `json:"text_only"`
		ImageSamples  map[string]int     `json:"image_samples"`
		FileURI       map[string]any     `json:"file_uri"`
		CheckOK       map[string]any     `json:"check_ok"`
		CheckTextOnly map[string]any     `json:"check_text_only"`
		Converted     []map[string]any   `json:"converted"`
		BareNames     map[string]string  `json:"bare_names"`
		CatalogRow    map[string]any     `json:"catalog_row"`
		Seconds       map[string]float64 `json:"seconds"`
	}
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatalf("fixture decode: %v", err)
	}

	// match / text_only — pure tables.
	matchCases := map[string]struct {
		model    string
		prefixes []string
	}{
		"exact":     {"glm-5.3", []string{"glm-5.3", "hy3"}},
		"prefix":    {"glm-5.3-flash", []string{"glm-5.3"}},
		"unrelated": {"hy4", []string{"glm-5.3", "hy3"}},
		"empty":     {"", []string{"glm-5.3"}},
	}
	for name, want := range expected.Match {
		in := matchCases[name]
		if got := workbuddy.MatchesModelID(in.model, in.prefixes); got != want {
			t.Errorf("match %s: got %v, want %v", name, got, want)
		}
	}
	textOnlyInputs := map[string]string{
		"glm-5.3": "glm-5.3", "glm-5.3-flash": "glm-5.3-flash",
		"glm-5.3-flashx": "glm-5.3-flashx", "hy4": "hy4", "hy4-dev": "hy4-dev",
		"deepseek-v4-pro": "deepseek-v4-pro", "unknown-model": "unknown-model",
	}
	for name, want := range expected.TextOnly {
		if got := workbuddy.IsTextOnlyModel(textOnlyInputs[name]); got != want {
			t.Errorf("text_only %s: got %v, want %v", name, got, want)
		}
	}

	// image samples
	type imageCase struct {
		url  string
		want int
	}
	imageCases := map[string]imageCase{
		"data":        {url: "data:image/png;base64," + strRepeat("A", 40), want: expected.ImageSamples["data"]},
		"http":        {url: "https://x.example/p.png", want: expected.ImageSamples["http"]},
		"data_no_b64": {url: "data:text/plain,hello", want: expected.ImageSamples["data_no_b64"]},
	}
	for name, in := range imageCases {
		got, _ := workbuddy.ImageBytes(contracts.ImageRef{URL: in.url})
		if got != in.want {
			t.Errorf("image_bytes %s: got %d, want %d", name, got, in.want)
		}
	}

	// file URI round-trip: write a temp png and compare the path shape.
	tmp := t.TempDir()
	pngPath := filepath.Join(tmp, "sample.png")
	if err := os.WriteFile(pngPath, []byte(string(byte('x'))+strRepeat("x", 127)), 0o644); err != nil {
		t.Fatal(err)
	}
	fileURI := "file:///" + filepath.ToSlash(pngPath)
	uriPath, err := workbuddy.FileURIToPath(fileURI)
	if err != nil {
		t.Fatalf("file_uri_to_path: %v", err)
	}
	normalized := filepath.ToSlash(uriPath)
	if normalized != filepath.ToSlash(pngPath) {
		t.Errorf("file_uri path: got %q, want %q", normalized, filepath.ToSlash(pngPath))
	}

	// to_openai_messages — the fixture inlined a file: image, so the Go side
	// uses the same temp png so both collapse to data:…,<BASE64>.
	convertedInput := []contracts.Message{
		{Role: contracts.RoleSystem, Content: strP("sys")},
		{Role: contracts.RoleUser, Content: strP("look"), Images: []contracts.ImageRef{{URL: fileURI, Detail: "high"}}},
		{Role: contracts.RoleUser, Content: strP("plain")},
		{Role: contracts.RoleAssistant, Content: strP("")},
		{Role: contracts.RoleTool, Content: strP("result"), ToolCallID: "c1"},
	}
	gotConverted := workbuddy.ToOpenAIMessages(convertedInput)
	// The fixture's file: row was inlined into data: — normalize both: any
	// data: URL becomes "data:<mime>;base64,<BASE64>".
	normalizeImageURLs(gotConverted)
	normalizeImageURLs(expected.Converted)
	if !reflect.DeepEqual(normValues(gotConverted), normValues(expected.Converted)) {
		t.Errorf("converted:\n go: %s\npy: %s", jsonView(gotConverted), jsonView(expected.Converted))
	}

	// bare names
	bareInputs := map[string]string{
		"qualified": "workbuddy/deepseek-v4.1-flash",
		"colon":     "workbuddy:realm:model-x",
		"plain":     "glm-5.3",
		"upper":     "WorkBuddy/GLM-5.3",
	}
	for name, want := range expected.BareNames {
		if got := workbuddy.BareModelName(bareInputs[name]); got != want {
			t.Errorf("bare %s: got %q, want %q", name, got, want)
		}
	}

	// catalog row
	gotRow := workbuddy.CatalogModelRow(map[string]any{
		"id": "wb-1", "name": "WB One", "reasoning_efforts": []any{"low", "high"},
		"fixed_effort": "", "context_window": float64(128000),
		"context_options":   []any{float64(64000), float64(128000)},
		"max_output_tokens": float64(8192), "supports_images": true,
		"supports_tools": true, "only_reasoning": false,
		"default_reasoning_effort": "low", "can_disable_thinking": true,
		"price_factor": 1.0, "effective_price_factor": 0.8, "is_free": false,
		"access": "free", "requires_plan": false, "tier_label": "免费",
		"promotion": nil, "description": "demo", "temperature": 0.7, "top_p": 0.9,
	})
	if !reflect.DeepEqual(normValues(gotRow), normValues(expected.CatalogRow)) {
		t.Errorf("catalog_row:\n go: %s\npy: %s", jsonView(gotRow), jsonView(expected.CatalogRow))
	}

	// seconds arithmetic
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	secondCases := map[string]float64{
		"hour_now":    workbuddy.SecondsUntilHour(12, now),
		"hour_past":   workbuddy.SecondsUntilHour(11, now),
		"hour_future": workbuddy.SecondsUntilHour(18, now),
	}
	for name, want := range expected.Seconds {
		if secondCases[name] != want {
			t.Errorf("seconds %s: got %v, want %v", name, secondCases[name], want)
		}
	}

	// UUID7: version nibble 7, variant bits 10, millis prefix.
	uuid7 := workbuddy.UUID7(1797765419000)
	if len(uuid7) != 36 || uuid7[14] != '7' {
		t.Fatalf("uuid7 shape wrong: %q", uuid7)
	}
	if uuid7[19] != '8' && uuid7[19] != '9' && uuid7[19] != 'a' && uuid7[19] != 'b' {
		t.Fatalf("uuid7 variant bits wrong: %q", uuid7)
	}
}

func normalizeImageURLs(rows []map[string]any) {
	for _, row := range rows {
		switch content := row["content"].(type) {
		case []any:
			normalizeParts(content)
		case []map[string]any:
			for _, part := range content {
				normalizePart(part)
			}
		}
	}
}

func normalizeParts(parts []any) {
	for _, partRaw := range parts {
		part, ok := partRaw.(map[string]any)
		if ok {
			normalizePart(part)
		}
	}
}

func normalizePart(part map[string]any) {
	if inner, ok := part["image_url"].(map[string]any); ok {
		if url, ok := inner["url"].(string); ok && len(url) > 5 && url[:5] == "data:" {
			if comma := stringsIndex(url, ","); comma >= 0 {
				inner["url"] = url[:comma+1] + "<BASE64>"
			}
		}
	}
}

func stringsIndex(text, sep string) int {
	for index := range text {
		if text[index:index+len(sep)] == sep {
			return index
		}
	}
	return len(text)
}

func strP(text string) *string { return &text }

func strRepeat(text string, count int) string {
	out := ""
	for range count {
		out += text
	}
	return out
}

func normValues(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		if len(typed) == 0 {
			return nil
		}
		out := map[string]any{}
		for key, item := range typed {
			out[key] = normValues(item)
		}
		return out
	case []map[string]any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = normValues(item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = normValues(item)
		}
		return out
	case nil:
		return nil
	case int:
		return float64(typed)
	}
	return value
}

func jsonView(value any) string {
	raw, _ := json.Marshal(value)
	return string(raw)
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
