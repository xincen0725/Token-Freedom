package quotastats_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/quotastats"
)

func normalize(t *testing.T, value any) any {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return out
}

type goldenAccount struct {
	UID            string                    `json:"uid"`
	Label          string                    `json:"label"`
	Nickname       string                    `json:"nickname"`
	DisabledReason string                    `json:"disabled_reason"`
	CooldownUntil  float64                   `json:"cooldown_until"`
	RefreshRevoked bool                      `json:"refresh_revoked"`
	ModelQuota     map[string]map[string]any `json:"model_quota"`
}

// TestBuildQuotaMatchesLegacyGolden replays the frozen pool + ledger fixture
// through BuildQuota and compares the whole payload against the real legacy
// console.quota_stats.build_quota (testdata/legacy_quota_golden.json): pinned
// budgets, hit counting, trailing-window fallback, reset-anchored and 5-hour
// windows, parked accounts (revoked / disabled / cooling), pool-known account
// expansion, alias normalisation, platform scoping and ledger-only fallback.
func TestBuildQuotaMatchesLegacyGolden(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "legacy_quota_golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Now       float64                   `json:"now"`
		Rows      []map[string]any          `json:"rows"`
		Accounts  []goldenAccount           `json:"accounts"`
		Scenarios map[string]map[string]any `json:"scenarios"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("golden decode: %v", err)
	}
	accounts := make([]quotastats.Account, 0, len(golden.Accounts))
	for _, row := range golden.Accounts {
		accounts = append(accounts, quotastats.Account{
			UID: row.UID, Label: row.Label, Nickname: row.Nickname,
			DisabledReason: row.DisabledReason, CooldownUntil: row.CooldownUntil,
			RefreshRevoked: row.RefreshRevoked, ModelQuota: row.ModelQuota,
		})
	}
	type run struct {
		name       string
		rows       []map[string]any
		accounts   []quotastats.Account
		platform   string
		freeModels []string
	}
	runs := []run{
		{"default", golden.Rows, accounts, "workbuddy", nil},
		{"custom_free", golden.Rows, accounts, "workbuddy", []string{"deepseek-v4.1-flash", "kimi-k3.2-flash"}},
		{"ledger_only", golden.Rows, nil, "workbuddy", nil},
		{"platform_empty", golden.Rows, accounts, "", nil},
	}
	for _, tc := range runs {
		t.Run(tc.name, func(t *testing.T) {
			got := normalize(t, quotastats.BuildQuota(tc.rows, tc.accounts, tc.platform, golden.Now, tc.freeModels))
			want := normalize(t, golden.Scenarios[tc.name])
			if !reflect.DeepEqual(got, want) {
				gotRaw, _ := json.MarshalIndent(got, "", " ")
				wantRaw, _ := json.MarshalIndent(want, "", " ")
				t.Fatalf("payload differs:\n got: %s\nwant: %s", gotRaw, wantRaw)
			}
		})
	}
	// The custom free list surfaces kimi-k3.2-flash with its 5-hour window.
	custom := quotastats.BuildQuota(golden.Rows, accounts, "workbuddy", golden.Now, []string{"kimi-k3.2-flash"})
	models := custom["models"].([]map[string]any)
	if len(models) != 1 || models[0]["model"] != "kimi-k3.2-flash" || models[0]["window_hours"] != 5 {
		t.Fatalf("custom free list models = %#v", models)
	}
}

func TestModelNameHelpers(t *testing.T) {
	if got := quotastats.BareModel("  apihub/zcode/GLM-5.4 "); got != "glm-5.4" {
		t.Errorf("BareModel = %q", got)
	}
	if got := quotastats.DisplayModel(" zcode/GLM-5.4 "); got != "GLM-5.4" {
		t.Errorf("DisplayModel = %q", got)
	}
	if got := quotastats.BareModel("plain"); got != "plain" {
		t.Errorf("BareModel(plain) = %q", got)
	}
	for model, want := range map[string]float64{
		"kimi-k3.2-flash": 18000, "zcode/Kimi-K3.2-Flash": 18000, "kimi-k3.2": 18000,
		"deepseek-v4.1-flash": 86400, "glm-5.3-flash": 86400, "": 86400,
	} {
		if got := quotastats.WindowSecondsFor(model); got != want {
			t.Errorf("WindowSecondsFor(%q) = %v, want %v", model, got, want)
		}
	}
}

// A zero now is accepted (wall clock), an empty pool still renders an empty
// model list, and unknown-now==0 reset instants do not blow up.
func TestBuildQuotaEmptyInputs(t *testing.T) {
	payload := quotastats.BuildQuota(nil, nil, "workbuddy", 0, nil)
	if models := payload["models"].([]map[string]any); len(models) != 0 {
		t.Fatalf("empty ledger with no pool must have no rows: %#v", models)
	}
	if payload["total_remaining"].(float64) != 0 || payload["window_hours"].(int) != 24 {
		t.Fatalf("empty payload = %#v", payload)
	}
	// With a known pool every reported model gets a row even with no spend.
	pool := []quotastats.Account{{UID: "u1", Nickname: "a@example.com"}}
	payload = quotastats.BuildQuota(nil, pool, "workbuddy", 1798776000, nil)
	models := payload["models"].([]map[string]any)
	names := []string{}
	for _, model := range models {
		names = append(names, model["model"].(string))
		if model["active"] != false {
			t.Errorf("idle model %v = active %v, want false", model["model"], model["active"])
		}
		// Pinned budgets are known even for an idle model; the rest estimate.
		pinned := model["model"] == "deepseek-v4.1-flash" || model["model"] == "glm-5.3-flash"
		if pinned && (model["budget_source"] != "known" || model["estimated"] != false) {
			t.Errorf("pinned idle model %v = %v/estimated %v", model["model"], model["budget_source"], model["estimated"])
		}
		if !pinned && (model["budget_source"] != "estimated" || model["estimated"] != true) {
			t.Errorf("estimated idle model %v = %v/estimated %v", model["model"], model["budget_source"], model["estimated"])
		}
	}
	want := []string{"deepseek-v4.1-flash", "glm-5.3-flash", "hy4.1-flash", "hy4flash-free"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("idle pool model order = %v, want %v", names, want)
	}
}
