package providers

import (
	"os"
	"path/filepath"
	"testing"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "providers.toml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadProvidersNormalisesLegacyShape(t *testing.T) {
	path := writeConfig(t, `
[[providers]]
id = "amd-intl"
platform = "amd-intl"
base_url = "http://127.0.0.1:8788/v1"
models = ["*"]
enabled = false
api_key_env = "AMD_KEY"

[[providers]]
id = "kiro-native"
platform = "kiro"
realm = "intl"
kind = "kiro-native"
base_url = "https://api.kiro.dev"
models = ["*", "auto"]
account_file = "data/kiro/accounts/<uid>.json"
`)
	providers, err := LoadProviders(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(providers) != 2 {
		t.Fatalf("providers = %d", len(providers))
	}
	if providers[0].Realm != "intl" || providers[0].MaxRPM != 30 ||
		providers[0].TimeoutSeconds != 120.0 || providers[0].HealthPath != "/health" {
		t.Fatalf("defaults not applied: %+v", providers[0])
	}
	if providers[0].Enabled {
		t.Fatal("enabled=false lost")
	}
	// kiro's "auto" filter is about the *list* entries, while the "*"
	// catch-all still admits every model — legacy filtered the id out of
	// an explicit whitelist, not out of a wildcard route.
	_ = providers[1]
	if !providers[1].MatchesModel("kiro-2.5") {
		t.Fatal("kiro * must still route real models")
	}
}

func TestModelsStringBecomesListAndEmptyDefaultsToWildcard(t *testing.T) {
	path := writeConfig(t, `
[[providers]]
id = "p"
platform = "p"
models = "m1"
`)
	providers, err := LoadProviders(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !providers[0].MatchesModel("m1") {
		t.Fatal("string models not normalised to list")
	}
	if providers[0].MatchesModel("m2") {
		t.Fatal("exact pattern matched unrelated model")
	}

	path = writeConfig(t, `
[[providers]]
id = "q"
platform = "q"
`)
	providers, err = LoadProviders(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !providers[0].MatchesModel("anything") {
		t.Fatal("missing models must default to *")
	}
}

func TestKiroAutoIsFilteredFromExplicitWhitelist(t *testing.T) {
	path := writeConfig(t, `
[[providers]]
id = "kiro-native"
platform = "kiro"
models = ["kiro-2.5", "auto"]
`)
	providers, err := LoadProviders(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	// The whitelist's explicit "auto" entry is gone …
	if providers[0].MatchesModel("auto") {
		t.Fatal("kiro auto entry must be filtered from an explicit whitelist")
	}
	if !providers[0].MatchesModel("kiro-2.5") {
		t.Fatal("kiro-2.5 must survive the filter")
	}
}

func TestResolveFirstMatchingEnabled(t *testing.T) {
	path := writeConfig(t, `
[[providers]]
id = "disabled"
platform = "p"
enabled = false
models = ["m1"]

[[providers]]
id = "alive"
platform = "q"
models = ["m1"]

[[providers]]
id = "tail"
platform = "r"
models = ["m1"]
`)
	providers, err := LoadProviders(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	got := Resolve(providers, "m1")
	if got == nil || got.ID != "alive" {
		t.Fatalf("resolve = %+v", got)
	}
	if Resolve(providers, "m9") != nil {
		t.Fatal("unmatched model resolved")
	}
}

func TestPrefixPattern(t *testing.T) {
	path := writeConfig(t, `
[[providers]]
id = "p"
platform = "p"
models = ["glm-*"]
`)
	providers, err := LoadProviders(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !providers[0].MatchesModel("glm-5.3") {
		t.Fatal("prefix wildcard did not match")
	}
	if providers[0].MatchesModel("qwen-3") {
		t.Fatal("prefix wildcard overmatched")
	}
}

func TestEnvAPIKeysResolution(t *testing.T) {
	path := writeConfig(t, `
[[providers]]
id = "p"
platform = "p"
api_key_env = "TF_TEST_PROVIDER_KEY"
api_keys = ["extra-1"]
`)
	providers, err := LoadProviders(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if keys := providers[0].EnvAPIKeys(); len(keys) != 1 || keys[0] != "extra-1" {
		t.Fatalf("env-absent keys = %v", keys)
	}
	t.Setenv("TF_TEST_PROVIDER_KEY", "from-env")
	if keys := providers[0].EnvAPIKeys(); len(keys) != 2 || keys[0] != "from-env" || keys[1] != "extra-1" {
		t.Fatalf("env-present keys = %v", keys)
	}
}

func TestUnreadableFileErrors(t *testing.T) {
	if _, err := LoadProviders(filepath.Join(t.TempDir(), "nope.toml")); err == nil {
		t.Fatal("missing file must error")
	}
}

// The workbuddy-native provider knobs load from the same TOML table:
// listed_models / exclude_models / max_concurrent / queue_timeout_seconds /
// account_file / legacy_account_file.
func TestWorkbuddyNativeKnobsLoad(t *testing.T) {
	path := writeConfig(t, `
[[providers]]
id = "workbuddy-intl"
platform = "workbuddy"
realm = "intl"
kind = "workbuddy-native"
base_url = "https://www.workbuddy.ai"
models = ["*"]
listed_models = ["deepseek-v4.1-flash-sg"]
exclude_models = ["auto", "max-model"]
max_concurrent = 3
queue_timeout_seconds = 20
legacy_account_file = "data/legacy-accounts"
`)
	providers, err := LoadProviders(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	got := providers[0]
	if got.Kind != "workbuddy-native" || len(got.ListedModels) != 1 || got.ListedModels[0] != "deepseek-v4.1-flash-sg" {
		t.Fatalf("listed_models = %v (kind %s)", got.ListedModels, got.Kind)
	}
	if len(got.ExcludeModels) != 2 || got.ExcludeModels[0] != "auto" {
		t.Fatalf("exclude_models = %v", got.ExcludeModels)
	}
	if got.MaxConcurrent != 3 {
		t.Fatalf("max_concurrent = %d", got.MaxConcurrent)
	}
	if got.QueueTimeoutSeconds != 20 {
		t.Fatalf("queue_timeout_seconds = %v", got.QueueTimeoutSeconds)
	}
	if got.LegacyAccountFile != "data/legacy-accounts" {
		t.Fatalf("legacy_account_file = %q", got.LegacyAccountFile)
	}
}
