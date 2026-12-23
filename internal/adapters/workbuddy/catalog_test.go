// Package workbuddy — P8 catalogue tests: the shipped snapshot and the live
// /v3/config parse. Ports legacy tests/test_workbuddy_catalog.py,
// tests/test_workbuddy_native.py (catalog/alias/list_models cases) and
// tests/test_model_guards.py (free/paid recognition).
package workbuddy_test

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
)

// useCatalogAsset points the catalogue at the local shipped snapshot and
// isolates the cache directory; skips when the local-only asset is absent.
func useCatalogAsset(t *testing.T) {
	t.Helper()
	asset := filepath.Join(repoRoot(), "_internal", "platform-assets", "workbuddy_catalog.json")
	if _, err := os.Stat(asset); err != nil {
		t.Skip("local workbuddy_catalog.json asset not present")
	}
	t.Setenv(workbuddy.CatalogAssetEnv, asset)
	dir := filepath.Join(t.TempDir(), "accounts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	t.Setenv(workbuddy.AccountsDirEnv, dir)
	t.Setenv(workbuddy.LegacyAccountsDirEnv, "")
}

func catalogIDs(rows []map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, row := range rows {
		id, _ := row["id"].(string)
		out[id] = row
	}
	return out
}

func TestCatalogIsShippedAndParses(t *testing.T) {
	useCatalogAsset(t)
	entries := workbuddy.CatalogEntries("intl")
	if len(entries) == 0 {
		t.Fatal("shipped catalogue is empty")
	}
	ids := catalogIDs(entries)
	if ids["deepseek-v4.1-flash"] == nil || ids["glm-5.3"] == nil {
		t.Fatalf("shipped catalogue misses key models: %v", ids)
	}
}

func TestCatalogMetadataTravelsWithTheModel(t *testing.T) {
	useCatalogAsset(t)
	rows := catalogIDs(workbuddy.CatalogEntries("intl"))
	flash := rows["deepseek-v4.1-flash"]
	if flash == nil {
		t.Fatal("deepseek-v4.1-flash missing")
	}
	if got, _ := flash["context_window"].(float64); got != 1_000_000 {
		t.Fatalf("context_window = %v, want 1000000", flash["context_window"])
	}
	if got, _ := flash["max_output_tokens"].(float64); got != 393_216 {
		t.Fatalf("max_output_tokens = %v, want 393216", flash["max_output_tokens"])
	}
	efforts, _ := flash["reasoning_efforts"].([]any)
	if len(efforts) != 3 || efforts[0] != "low" || efforts[1] != "high" || efforts[2] != "max" {
		t.Fatalf("reasoning_efforts = %v", flash["reasoning_efforts"])
	}
	if flash["default_reasoning_effort"] != "high" {
		t.Fatalf("default_reasoning_effort = %v", flash["default_reasoning_effort"])
	}
	if flash["can_disable_thinking"] != true {
		t.Fatalf("can_disable_thinking = %v", flash["can_disable_thinking"])
	}
	if got, _ := flash["price_factor"].(float64); got != 0.0 {
		t.Fatalf("price_factor = %v, want 0.0", flash["price_factor"])
	}
	if flash["is_free"] != true {
		t.Fatalf("is_free = %v", flash["is_free"])
	}
}

func TestCatalogFoldsFreeAndPaidTwins(t *testing.T) {
	useCatalogAsset(t)
	rows := workbuddy.ListCatalogModels(workbuddy.ModelListOptions{Realm: "intl"})
	ids := catalogIDs(rows)
	if ids["deepseek-v4.1-flash"] == nil {
		t.Fatal("free twin not listed")
	}
	if ids["deepseek-v4.1-flash-sg"] != nil {
		t.Fatal("paid twin should be folded")
	}
	if ids["hy4flash-free"] == nil {
		t.Fatal("hy4flash-free not listed")
	}
	if ids["hy4flash"] != nil {
		t.Fatal("hy4flash should be folded")
	}
}

func TestAnOperatorCanNameThePaidTwinToUnfoldIt(t *testing.T) {
	useCatalogAsset(t)
	rows := workbuddy.ListCatalogModels(workbuddy.ModelListOptions{
		Realm:        "intl",
		ListedModels: []string{"deepseek-v4.1-flash-sg"},
	})
	ids := catalogIDs(rows)
	if ids["deepseek-v4.1-flash"] == nil || ids["deepseek-v4.1-flash-sg"] == nil {
		t.Fatalf("named pair did not both list: %v", ids)
	}
	paid := ids["deepseek-v4.1-flash-sg"]
	if got, _ := paid["price_factor"].(float64); got != 0.11 {
		t.Fatalf("paid price_factor = %v, want 0.11", paid["price_factor"])
	}
	if paid["is_free"] != false {
		t.Fatalf("paid is_free = %v", paid["is_free"])
	}
	if ids["hy4flash"] != nil {
		t.Fatal("only the named pair unfolds")
	}
}

func TestALegacyIDIsKeptAsABareRow(t *testing.T) {
	useCatalogAsset(t)
	rows := workbuddy.ListCatalogModels(workbuddy.ModelListOptions{
		Realm:  "intl",
		Models: []string{"*", "hy3"},
	})
	ids := catalogIDs(rows)
	hy3 := ids["hy3"]
	if hy3 == nil {
		t.Fatal("hy3 bare row missing")
	}
	if value, present := hy3["price_factor"]; present && value != nil {
		t.Fatalf("bare row price_factor = %v, want absent or nil", value)
	}
	if hy3["display_name"] != "hy3" || hy3["owned_by"] != "workbuddy" {
		t.Fatalf("bare row shape = %v", hy3)
	}
}

func TestANewUpstreamModelShowsUpWithoutAConfigEdit(t *testing.T) {
	useCatalogAsset(t)
	rows := catalogIDs(workbuddy.ListCatalogModels(workbuddy.ModelListOptions{Realm: "intl"}))
	for _, id := range []string{"minimax-m4", "gemini-4-argon"} {
		if rows[id] == nil {
			t.Fatalf("%s missing from the model list", id)
		}
	}
}

func TestExcludeModelsRemovesRoutingAliasesOnly(t *testing.T) {
	useCatalogAsset(t)
	rows := workbuddy.ListCatalogModels(workbuddy.ModelListOptions{
		Realm:         "intl",
		Models:        []string{"*"},
		ExcludeModels: []string{"auto", "max-model", "quick-answer"},
	})
	ids := catalogIDs(rows)
	for _, alias := range []string{"auto", "max-model", "quick-answer"} {
		if ids[alias] != nil {
			t.Fatalf("alias %s still listed", alias)
		}
	}
	if ids["minimax-m4"] == nil || ids["deepseek-v4.1-flash"] == nil {
		t.Fatal("a real model was hidden by the blacklist")
	}
}

func TestExcludeModelsIsCaseInsensitive(t *testing.T) {
	useCatalogAsset(t)
	rows := workbuddy.ListCatalogModels(workbuddy.ModelListOptions{
		Realm:         "intl",
		ExcludeModels: []string{"MiniMax-M4"},
	})
	if catalogIDs(rows)["minimax-m4"] != nil {
		t.Fatal("case-insensitive blacklist did not remove minimax-m4")
	}
}

func TestTheWildcardNeverBecomesARow(t *testing.T) {
	useCatalogAsset(t)
	rows := workbuddy.ListCatalogModels(workbuddy.ModelListOptions{
		Realm:  "intl",
		Models: []string{"*", "hy3"},
	})
	ids := catalogIDs(rows)
	if ids["*"] != nil {
		t.Fatal("wildcard became a model row")
	}
	if len(ids) == 0 {
		t.Fatal("no rows")
	}
}

func TestAliasesAreNotListed(t *testing.T) {
	useCatalogAsset(t)
	for _, entry := range workbuddy.CatalogEntries("intl") {
		id, _ := entry["id"].(string)
		if workbuddy.NonModelIDs[id] {
			t.Fatalf("alias %s came through entries()", id)
		}
	}
}

func TestAliasFilterAppliesToALiveCacheToo(t *testing.T) {
	useCatalogAsset(t)
	dir := filepath.Join(t.TempDir(), "accounts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	t.Setenv(workbuddy.AccountsDirEnv, dir)
	t.Setenv(workbuddy.LegacyAccountsDirEnv, "")
	if _, err := workbuddy.SaveCatalog("intl", []map[string]any{
		{"id": "auto", "supports_images": false},
		{"id": "glm-5.3", "supports_images": true},
		{"id": "deepseek-v4.1-flash", "supports_images": true},
	}); err != nil {
		t.Fatalf("save: %v", err)
	}
	entries := workbuddy.CatalogEntries("intl")
	ids := catalogIDs(entries)
	if ids["auto"] != nil {
		t.Fatal("a live cache restored a routing alias")
	}
	if ids["glm-5.3"]["supports_images"] != false {
		t.Fatal("text-only model kept supports_images=true from an old cache")
	}
	if ids["deepseek-v4.1-flash"]["supports_images"] != true {
		t.Fatal("multimodal model lost supports_images")
	}
}

func TestCatalogReportsWhatTheClientWouldDo(t *testing.T) {
	useCatalogAsset(t)
	rows := catalogIDs(workbuddy.CatalogEntries("intl"))
	if rows["glm-5.3"]["supports_images"] != false {
		t.Fatal("glm-5.3 must report supports_images=false")
	}
	if rows["glm-5.3-flash"]["supports_images"] != true {
		t.Fatal("glm-5.3-flash is a multimodal exception")
	}
	if rows["hy4std"]["supports_images"] != true {
		t.Fatal("hy4std must report supports_images=true")
	}
}

func TestModelIsFreeReadsTheCatalogue(t *testing.T) {
	useCatalogAsset(t)
	if !workbuddy.ModelIsFree("deepseek-v4.1-flash", "intl") {
		t.Fatal("deepseek-v4.1-flash should be free")
	}
	if workbuddy.ModelIsFree("deepseek-v4.1-pro", "intl") {
		t.Fatal("an unknown model is treated as paid")
	}
	if workbuddy.ModelIsFree("no-such-model-at-all", "intl") {
		t.Fatal("an unknown model is treated as paid")
	}
	if workbuddy.ModelIsFree("workbuddy/deepseek-v4.1-flash", "intl") == false {
		t.Fatal("platform-qualified id must strip to the bare name")
	}
}

func TestCatalogEntryStripsThePlatformPrefix(t *testing.T) {
	useCatalogAsset(t)
	entry := workbuddy.CatalogEntry("workbuddy/GLM-5.3", "intl")
	if entry == nil || entry["id"] != "glm-5.3" {
		t.Fatalf("entry = %v", entry)
	}
	if workbuddy.CatalogEntry("nope", "intl") != nil {
		t.Fatal("unknown model resolved an entry")
	}
}

func TestFactorFromCredits(t *testing.T) {
	for _, tc := range []struct {
		raw  any
		want float64
		ok   bool
	}{
		{"x0.11", 0.11, true},
		{"x0.00", 0.0, true},
		{"1.3x0.5", 0.5, true},
		{"1.3x Credit", 0, false},
		{"free", 0, false},
		{nil, 0, false},
	} {
		got := workbuddy.FactorFromCredits(tc.raw)
		if tc.ok {
			if got == nil || *got != tc.want {
				t.Fatalf("FactorFromCredits(%v) = %v, want %v", tc.raw, got, tc.want)
			}
		} else if got != nil {
			t.Fatalf("FactorFromCredits(%v) = %v, want nil", tc.raw, got)
		}
	}
}

// configDoc is a synthetic /v3/config: a wrapped data object with a paid
// model, a free/paid twin pair, a media model, a subscription tier and a
// running promotion.
func configDoc() map[string]any {
	factor := 0.5
	_ = factor
	return map[string]any{
		"data": map[string]any{
			"models": []any{
				map[string]any{
					"id": "alpha-1", "name": "Alpha One", "credits": "x0.20",
					"maxInputTokens": float64(200000), "maxOutputTokens": float64(32000),
					"supportsImages": true, "supportsToolCall": true,
					"reasoning": map[string]any{
						"supportedEfforts": []any{"low", "high"},
						"defaultEffort":    "high", "canDisableThinking": true,
					},
					"temperature": float64(0.7), "top_p": float64(0.9),
					"vendor": "acme", "descriptionZh": "阿尔法",
					"contextWindow": map[string]any{"supportedLengths": []any{100000, 200000}},
				},
				map[string]any{"id": "alpha-1", "name": "duplicate row"},
				map[string]any{"id": "alpha-free", "name": "Alpha Free", "credits": "x0.00"},
				map[string]any{"id": "alpha-paid", "name": "Alpha Paid", "credits": "x0.30"},
				map[string]any{"id": "alpha-plan", "name": "Alpha Plan", "credits": "x1.5"},
				map[string]any{"id": "alpha-promo", "name": "Alpha Promo", "credits": "x0.40"},
				map[string]any{"id": "draw-1", "name": "Draw", "tags": []any{"text-to-image"}},
				map[string]any{"id": "", "name": "no id"},
				"not-a-dict",
			},
			"modelPromotions": []any{
				map[string]any{
					"id": "p1", "modelIds": []any{"alpha-promo"},
					"discount": map[string]any{"factor": 0.5},
					"badge":    map[string]any{"label": "半价", "color": "red"},
					"schedule": map[string]any{"validFrom": "2026-01-01T00:00:00", "validUntil": "2030-01-01T00:00:00"},
				},
			},
			"modelTiers": []any{
				map[string]any{"accessMode": "paywall", "modelIds": []any{"alpha-plan"}, "badge": map[string]any{"label": "Pro"}},
			},
			"productFeaturesConfig": map[string]any{
				"ModelRateLimitCap": map[string]any{
					"lines": []any{
						map[string]any{"freeId": "alpha-free", "paidId": "alpha-paid"},
					},
				},
			},
		},
	}
}

func TestParseConfigReadsTheConfigDocument(t *testing.T) {
	now := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	rows := workbuddy.ParseConfig(configDoc(), now)
	ids := catalogIDs(rows)
	if len(rows) != 5 {
		t.Fatalf("rows = %d, want 5 (dupe, media, empty dropped): %v", len(rows), ids)
	}
	if ids["draw-1"] != nil || ids[""] != nil {
		t.Fatal("media or empty row survived")
	}
	alpha := ids["alpha-1"]
	if alpha["name"] != "Alpha One" || alpha["vendor"] != "acme" || alpha["description"] != "阿尔法" {
		t.Fatalf("identity fields = %v", alpha)
	}
	if got, _ := alpha["price_factor"].(float64); got != 0.20 {
		t.Fatalf("price_factor = %v, want 0.20", got)
	}
	if alpha["access"] != "credits" || alpha["is_free"] != false || alpha["listed"] != true {
		t.Fatalf("access/free/listed = %v %v %v", alpha["access"], alpha["is_free"], alpha["listed"])
	}
	if alpha["supports_tools"] != true {
		t.Fatal("supports_tools lost")
	}
	if alpha["can_disable_thinking"] != true || alpha["default_reasoning_effort"] != "high" {
		t.Fatalf("reasoning fields = %v %v", alpha["can_disable_thinking"], alpha["default_reasoning_effort"])
	}
	if efforts, _ := alpha["reasoning_efforts"].([]any); len(efforts) != 2 {
		t.Fatalf("reasoning_efforts = %v", alpha["reasoning_efforts"])
	}
	if options, _ := alpha["context_options"].([]any); len(options) != 2 {
		t.Fatalf("context_options = %v", alpha["context_options"])
	}
	free := ids["alpha-free"]
	if free["access"] != "free" || free["is_free"] != true {
		t.Fatalf("free row = %v", free)
	}
	if free["listed"] != true || free["variant_of"] != "" {
		t.Fatalf("free twin should be the listed one: %v", free)
	}
	paid := ids["alpha-paid"]
	if paid["listed"] != false || paid["variant_of"] != "alpha-free" {
		t.Fatalf("paid twin = %v / %v", paid["listed"], paid["variant_of"])
	}
	plan := ids["alpha-plan"]
	if plan["access"] != "subscription" || plan["requires_plan"] != true || plan["tier_label"] != "Pro" {
		t.Fatalf("plan row = %v %v %v", plan["access"], plan["requires_plan"], plan["tier_label"])
	}
	promo := ids["alpha-promo"]
	if promo["access"] != "trial" {
		t.Fatalf("promo access = %v", promo["access"])
	}
	if got, _ := promo["effective_price_factor"].(float64); got != 0.20 {
		t.Fatalf("effective_price_factor = %v, want 0.20 (0.40 * 0.5)", promo["effective_price_factor"])
	}
	promotion, _ := promo["promotion"].(map[string]any)
	if promotion == nil || promotion["label"] != "半价" || promotion["active"] != true {
		t.Fatalf("promotion = %v", promotion)
	}
}

func TestParseConfigHonoursThePromotionWindow(t *testing.T) {
	doc := configDoc()
	inside := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	outside := time.Date(2031, 6, 1, 0, 0, 0, 0, time.UTC)
	promo := catalogIDs(workbuddy.ParseConfig(doc, inside))["alpha-promo"]
	if promo["access"] != "trial" {
		t.Fatalf("inside window access = %v", promo["access"])
	}
	expired := catalogIDs(workbuddy.ParseConfig(doc, outside))["alpha-promo"]
	if expired["access"] != "credits" {
		t.Fatalf("expired promo access = %v", expired["access"])
	}
	if got, _ := expired["effective_price_factor"].(float64); got != 0.40 {
		t.Fatalf("expired effective price = %v, want 0.40", expired["effective_price_factor"])
	}
}

func TestParseConfigRefusesJunk(t *testing.T) {
	now := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	for _, payload := range []any{nil, "text", 42.0, []any{}, map[string]any{}, map[string]any{"data": map[string]any{"models": "no"}}} {
		if rows := workbuddy.ParseConfig(payload, now); len(rows) != 0 {
			t.Fatalf("ParseConfig(%v) = %d rows, want 0", payload, len(rows))
		}
	}
	// A flat document (no data wrapper) is read too.
	flat := map[string]any{"models": []any{map[string]any{"id": "flat-1", "credits": "x0.10"}}}
	if rows := workbuddy.ParseConfig(flat, now); len(rows) != 1 || rows[0]["id"] != "flat-1" {
		t.Fatalf("flat parse = %v", rows)
	}
}

// fakeDoer answers one request and records what it saw.
type fakeDoer struct {
	status int
	body   string
	err    error
	method string
	url    string
	header http.Header
}

func (f *fakeDoer) Do(req *http.Request) (*http.Response, error) {
	f.method = req.Method
	f.url = req.URL.String()
	f.header = req.Header.Clone()
	if f.err != nil {
		return nil, f.err
	}
	return &http.Response{
		StatusCode: f.status,
		Body:       io.NopCloser(strings.NewReader(f.body)),
		Header:     make(http.Header),
	}, nil
}

func TestRefreshCatalogFetchesAndCaches(t *testing.T) {
	useCatalogAsset(t)
	doer := &fakeDoer{status: 200, body: `{"data":{"models":[{"id":"alpha-1","credits":"x0.20"},{"id":"alpha-free","credits":"x0.00"}]}}`}
	count := workbuddy.RefreshCatalog("example.invalid", "tok", "u1", "intl", doer, 5*time.Second)
	if count != 2 {
		t.Fatalf("count = %d, want 2", count)
	}
	if doer.method != http.MethodGet || doer.url != "https://example.invalid/v3/config" {
		t.Fatalf("request = %s %s", doer.method, doer.url)
	}
	if doer.header.Get("Authorization") != "Bearer tok" || doer.header.Get("X-User-Id") != "u1" || doer.header.Get("X-Domain") != "example.invalid" {
		t.Fatalf("headers = %v", doer.header)
	}
	if doer.header.Get("X-Product") != "SaaS" || doer.header.Get("User-Agent") != "WorkBuddy/5.9.4" {
		t.Fatalf("product/UA headers = %v", doer.header)
	}
	entries := catalogIDs(workbuddy.CatalogEntries("intl"))
	if entries["alpha-1"] == nil {
		t.Fatal("fetched catalogue not served from cache")
	}
	if len(entries) != 2 {
		t.Fatalf("live cache rows = %d, want 2", len(entries))
	}
	info := workbuddy.CatalogCacheInfo("intl")
	if info["source"] != "live" {
		t.Fatalf("cache info source = %v", info["source"])
	}
	cached := workbuddy.CachedCatalog("intl", -1, time.Now())
	if len(cached) != 2 {
		t.Fatalf("cached rows = %d", len(cached))
	}
	if expired := workbuddy.CachedCatalog("intl", 0, time.Now().Add(time.Hour)); expired != nil {
		t.Fatal("an expired cache was still served")
	}
}

func TestRefreshCatalogKeepsTheOldCatalogueOnFailure(t *testing.T) {
	useCatalogAsset(t)
	good := &fakeDoer{status: 200, body: `{"models":[{"id":"alpha-1"}]}`}
	if count := workbuddy.RefreshCatalog("example.invalid", "tok", "u1", "intl", good, time.Second); count != 1 {
		t.Fatalf("seed refresh count = %d", count)
	}
	for _, tc := range []*fakeDoer{
		{status: 500, body: `{"models":[{"id":"new-model"}]}`},
		{status: 200, body: `{"models":[]}`},
		{status: 200, body: `not json`},
		{status: 200, body: `{"models":[{"id":"x"}]}`, err: io.ErrUnexpectedEOF},
	} {
		if count := workbuddy.RefreshCatalog("example.invalid", "tok", "u1", "intl", tc, time.Second); count != 0 {
			t.Fatalf("failed refresh count = %d, want 0", count)
		}
	}
	entries := catalogIDs(workbuddy.CatalogEntries("intl"))
	if entries["alpha-1"] == nil || entries["new-model"] != nil {
		t.Fatalf("old catalogue was not kept: %v", entries)
	}
}

func TestCatalogCacheInfoIsShippedWithoutALiveCache(t *testing.T) {
	useCatalogAsset(t)
	info := workbuddy.CatalogCacheInfo("intl")
	if info["source"] != "shipped" || info["label"] != "随包快照" {
		t.Fatalf("cold cache info = %v", info)
	}
	if at, _ := info["at"].(float64); at != 0 {
		t.Fatalf("cold cache at = %v, want 0", info["at"])
	}
}

func TestAccountsDirHonoursBothEnvNames(t *testing.T) {
	t.Setenv(workbuddy.AccountsDirEnv, "x/go")
	t.Setenv(workbuddy.LegacyAccountsDirEnv, "x/legacy")
	if got := workbuddy.AccountsDir(); got != "x/go" {
		t.Fatalf("accounts dir = %s, want x/go", got)
	}
	t.Setenv(workbuddy.AccountsDirEnv, "")
	if got := workbuddy.AccountsDir(); got != "x/legacy" {
		t.Fatalf("accounts dir = %s, want x/legacy", got)
	}
	t.Setenv(workbuddy.LegacyAccountsDirEnv, "")
	if got := workbuddy.AccountsDir(); got != workbuddy.DefaultAccountsDir {
		t.Fatalf("accounts dir = %s, want %s", got, workbuddy.DefaultAccountsDir)
	}
}
