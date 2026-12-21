package qoder_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/qoder"
)

// Legacy test_parse_ide_text_reads_the_chinese_table.
func TestParseIDETextReadsTheChineseTable(t *testing.T) {
	texts := qoder.ParseIDEText(map[string]any{
		"zh": map[string]any{
			"modelSelector.item.qmodel_latest":             "Qwen4-Max",
			"modelSelector.item.qmodel_latest.description": "最强模型",
		},
		"en": map[string]any{"modelSelector.item.qmodel_latest": "Qwen4-Max"},
	})
	if texts["modelSelector.item.qmodel_latest"] != "Qwen4-Max" {
		t.Errorf("name: %v", texts)
	}
	if texts["modelSelector.item.qmodel_latest.description"] != "最强模型" {
		t.Errorf("description: %v", texts)
	}
}

// Legacy test_parse_ide_text_falls_back_to_another_locale: a missing zh
// must not drop the text.
func TestParseIDETextFallsBackToAnotherLocale(t *testing.T) {
	texts := qoder.ParseIDEText(map[string]any{"en": map[string]any{"k": "v"}})
	if texts["k"] != "v" {
		t.Errorf("fallback: %v", texts)
	}
}

// Legacy test_parse_ide_text_tolerates_a_bad_document.
func TestParseIDETextToleratesABadDocument(t *testing.T) {
	if texts := qoder.ParseIDEText(nil); len(texts) != 0 {
		t.Errorf("nil: %v", texts)
	}
	texts := qoder.ParseIDEText(map[string]any{
		"zh": "not-a-table",
		"en": map[string]any{"a": "b"},
	})
	if texts["a"] != "b" || texts["zh"] != "" {
		t.Errorf("bad zh: %v", texts)
	}
}

// Legacy test_merge_ide_text_adds_the_description.
func TestMergeIDETextAddsTheDescription(t *testing.T) {
	catalog := map[string]map[string]any{
		"qmodel_latest": {"key": "qmodel_latest", "display_name": "Qwen4-Max"},
	}
	texts := map[string]string{
		"modelSelector.item.qmodel_latest":             "Qwen4-Max",
		"modelSelector.item.qmodel_latest.description": "千问最强模型",
	}
	merged := qoder.MergeIDEText(catalog, texts)
	if merged["qmodel_latest"]["description"] != "千问最强模型" {
		t.Errorf("description: %v", merged)
	}
}

// Legacy test_merge_ide_text_never_renames_the_model: display_name is
// the public model id; the Chinese label goes to its own field.
func TestMergeIDETextNeverRenamesTheModel(t *testing.T) {
	catalog := map[string]map[string]any{
		"k1": {"key": "k1", "display_name": "Stable-Name"},
	}
	merged := qoder.MergeIDEText(catalog, map[string]string{
		"modelSelector.item.k1": "另一个名字",
	})
	if merged["k1"]["display_name"] != "Stable-Name" {
		t.Error("display_name must never be renamed")
	}
	if merged["k1"]["display_name_zh"] != "另一个名字" {
		t.Errorf("zh name: %v", merged["k1"])
	}
}

// Legacy test_merge_ide_text_keeps_an_existing_description: a
// description the catalogue already carries is more specific.
func TestMergeIDETextKeepsAnExistingDescription(t *testing.T) {
	catalog := map[string]map[string]any{
		"k1": {"key": "k1", "description": "from-catalog"},
	}
	merged := qoder.MergeIDEText(catalog, map[string]string{
		"modelSelector.item.k1.description": "from-ide-text",
	})
	if merged["k1"]["description"] != "from-catalog" {
		t.Errorf("existing wins: %v", merged["k1"])
	}
}

// Legacy test_merge_ide_text_is_a_no_op_without_texts.
func TestMergeIDETextIsANoOpWithoutTexts(t *testing.T) {
	catalog := map[string]map[string]any{"k1": {"key": "k1"}}
	if merged := qoder.MergeIDEText(catalog, nil); merged["k1"]["key"] != "k1" {
		t.Errorf("no-op: %v", merged)
	}
}

// The cached dynamic text loads when a fetch ever succeeded, and a
// corrupt cache reads empty, never fatal.
func TestLoadIDETextFromCache(t *testing.T) {
	dir := t.TempDir()
	if texts := qoder.LoadIDEText(dir); len(texts) != 0 {
		t.Errorf("missing cache: %v", texts)
	}
	raw, _ := json.Marshal(map[string]any{
		"zh": map[string]any{"modelSelector.item.k1": "模型一"},
	})
	os.WriteFile(filepath.Join(dir, "ide-text-cache.json"), raw, 0o644)
	texts := qoder.LoadIDEText(dir)
	if texts["modelSelector.item.k1"] != "模型一" {
		t.Errorf("cached: %v", texts)
	}
	os.WriteFile(filepath.Join(dir, "ide-text-cache.json"), []byte("{nope"), 0o644)
	if texts := qoder.LoadIDEText(dir); len(texts) != 0 {
		t.Errorf("corrupt cache: %v", texts)
	}
}
