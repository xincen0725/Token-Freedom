package orca_test

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/orca"
)

// The sample chunk is the recorded 2026-12-04 capture, function name
// k() — the anchor is structural, not a function name.
const sampleChunk = `function k(){return[{text:"Deepseek-V4-Pro",value:"deepseek-v4-pro",type:k.DEFAULT,icon:(0,w.jsx)(_,{name:"deepseek"}),model:"TokenHub/deepseek-v4-pro",priceRate:0,showPriceRate:"0"},{text:"GLM-5.3",value:"glm-5.3",type:k.DEFAULT,icon:(0,w.jsx)(_,{name:"glm"}),model:"TokenHub/glm-5.3",priceRate:0,showPriceRate:"0"},{text:"Hy4-preview",value:"hunyuan4",type:k.DEFAULT,icon:(0,w.jsx)(_,{name:"hunyuan"}),model:"Hunyuan3/hy4-preview",priceRate:1,showPriceRate:"0"}]}`

// Legacy test_the_web_bundle_yields_the_catalogue.
func TestTheWebBundleYieldsTheCatalogue(t *testing.T) {
	models := orca.ParseWebCatalog(sampleChunk)
	want := []string{
		"TokenHub/deepseek-v4-pro",
		"TokenHub/glm-5.3",
		"Hunyuan3/hy4-preview",
	}
	if len(models) != len(want) {
		t.Fatalf("models: %d", len(models))
	}
	for index, id := range want {
		if models[index].UpstreamID != id {
			t.Errorf("ids[%d]: %s", index, models[index].UpstreamID)
		}
	}
	if models[0].DisplayName != "Deepseek-V4-Pro" {
		t.Errorf("display: %s", models[0].DisplayName)
	}
	if !models[0].IsFree() {
		t.Error("priceRate 0 must read free")
	}
	if models[2].IsFree() {
		t.Error("priceRate 1 = metered; misreading it mislabels a paid model")
	}
}

// Legacy test_an_unrelated_array_in_the_same_chunk_is_not_read_as_models.
func TestAnUnrelatedArrayIsNotReadAsModels(t *testing.T) {
	chunk := sampleChunk + `;function X(){return[{text:"foreign",value:"x",type:0,model:"X/y",priceRate:0}]}`
	models := orca.ParseWebCatalog(chunk)
	for _, model := range models {
		if model.UpstreamID == "X/y" {
			t.Error("an unrelated array must not merge in as invented models")
		}
	}
}

// Legacy test_a_renamed_chunk_yields_nothing_rather_than_guessing: the
// function name changed is NOT a failure (the anchor is structural);
// what returns empty is a missing array or an unclosed one.
func TestARenamedChunkYieldsNothingRatherThanGuessing(t *testing.T) {
	if models := orca.ParseWebCatalog(""); len(models) != 0 {
		t.Error("empty chunk")
	}
	if models := orca.ParseWebCatalog("function J(){return 1}"); len(models) != 0 {
		t.Error("no array")
	}
	if models := orca.ParseWebCatalog(`return[{text:"x",value:"y"`); len(models) != 0 {
		t.Error("unclosed array must not parse")
	}
	// The k() spelling parses fine: the anchor is structural.
	if models := orca.ParseWebCatalog(sampleChunk); len(models) == 0 {
		t.Error("a renamed function must still parse")
	}
}

// ChunkURL: hash included, nil on absence.
func TestChunkURLPullsTheHashedChunk(t *testing.T) {
	html := `<script src="https://static.orcaterm.ai/x/ot_ai_packages.9f3a2c1d.js">`
	url := orca.ChunkURL(html)
	if !strings.Contains(url, "ot_ai_packages.") || !strings.HasSuffix(url, ".js") {
		t.Errorf("url: %s", url)
	}
	if got := orca.ChunkURL("no chunk here"); got != "" {
		t.Errorf("absence: %s", got)
	}
}

// Legacy apply semantics: only additions and price facts travel; removal
// is deliberately not implemented.
func TestApplyWebCatalogOnlyAddsAndPrices(t *testing.T) {
	// Restore the shipped table afterwards: the overlay mutates it in
	// place, exactly like the legacy module-global.
	save := map[string]orca.ModelCaps{}
	for id, caps := range orca.Catalog {
		save[id] = caps
	}
	defer func() {
		orca.Catalog = save
	}()
	models := []orca.WebModel{
		{UpstreamID: "Hunyuan3/hy4-preview", DisplayName: "Hy4-preview", PickerValue: "hunyuan4", PriceRate: 0},
		{UpstreamID: "TokenHub/glm-new", DisplayName: "GLM-New", PickerValue: "glm-new", PriceRate: 1},
	}
	added, prices := orca.ApplyWebCatalog(models)
	if len(added) != 1 || added[0] != "TokenHub/glm-new" {
		t.Errorf("added: %v", added)
	}
	if prices["Hunyuan3/hy4-preview"] != 0 || prices["TokenHub/glm-new"] != 1 {
		t.Errorf("prices: %v", prices)
	}
	// The added entry carries its name and nothing else: context and
	// tiers stay unknown.
	entry := orca.Catalog["TokenHub/glm-new"]
	if entry.DisplayName != "GLM-New" || len(entry.ThinkingLevels) != 0 ||
		entry.ContextInput != 0 || entry.SupportsImage {
		t.Errorf("entry must carry no invented capabilities: %+v", entry)
	}
	// A model missing from the web list is never dropped: every shipped
	// id survives.
	if _, ok := orca.Catalog["TokenHub/glm-5.2"]; !ok {
		t.Error("removal is not implemented — a missing picker row still serves upstream")
	}
}
