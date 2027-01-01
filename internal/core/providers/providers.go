// Package providers ports the provider-list loading surface of legacy
// config.py (_providers) plus the routing allow-list matcher
// (models.matches_model). It is the P4-c backhalf: a direct sidecar mode
// reads *only* the new gateway's own config file — never the legacy
// config.toml — and keys arrive via the api_key_env indirection, exactly
// as the legacy example declares them.
package providers

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/BurntSushi/toml"
)

// ConfigFileParity holds the doc-level shape this loader understands.
type ConfigFileParity struct {
	Providers []ProviderConfig `toml:"providers"`
}

// ProviderConfig is one provider table, mirroring the legacy ProviderConfig
// fields the sidecar path reads. Raw extra fields are preserved so a newer
// legacy key never silently drops an older file's intent.
type ProviderConfig struct {
	ID              string             `json:"id" toml:"id"`
	Platform        string             `json:"platform" toml:"platform"`
	Realm           string             `json:"realm" toml:"realm"`
	BaseURL         string             `json:"base_url" toml:"base_url"`
	Protocol        string             `json:"protocol" toml:"protocol"`
	Kind            string             `json:"kind" toml:"kind"`
	MaxRPM          int                `json:"max_rpm" toml:"max_rpm"`
	Models          []string           `json:"models" toml:"models"`
	HealthPath      string             `json:"health_path" toml:"health_path"`
	Enabled         bool               `json:"enabled" toml:"enabled"`
	TimeoutSeconds  float64            `json:"timeout_seconds" toml:"timeout_seconds"`
	AllowRemote     bool               `json:"allow_remote" toml:"allow_remote"`
	APIKeyEnv       string             `json:"api_key_env" toml:"api_key_env"`
	APIKey          string             `json:"api_key" toml:"api_key"`
	APIKeys         []string           `json:"api_keys" toml:"api_keys"`
	QuotaTTLSeconds float64            `json:"quota_ttl_seconds" toml:"quota_ttl_seconds"`
	EgressID        string             `json:"egress_id" toml:"egress_id"`
	Proxy           string             `json:"proxy" toml:"proxy"`
	KeySettings     map[string]KeySpec `json:"key_settings" toml:"key_settings"`
	// Native-kind knobs the workbuddy pool reads (legacy ProviderConfig
	// fields: listed_models / exclude_models / max_concurrent /
	// queue_timeout_seconds / account_file / legacy_account_file).
	AccountFile         string   `json:"account_file" toml:"account_file"`
	LegacyAccountFile   string   `json:"legacy_account_file" toml:"legacy_account_file"`
	MaxConcurrent       int      `json:"max_concurrent" toml:"max_concurrent"`
	QueueTimeoutSeconds float64  `json:"queue_timeout_seconds" toml:"queue_timeout_seconds"`
	ListedModels        []string `json:"listed_models" toml:"listed_models"`
	ExcludeModels       []string `json:"exclude_models" toml:"exclude_models"`
	// Origin records where this descriptor came from (legacy
	// ProviderConfig.origin): "config" for the deployment file or "runtime"
	// for console-created routes.
	Origin string `json:"origin" toml:"origin"`

	modelPatterns []string
}

// KeySpec is one per-key override inside the provider's key_settings table.
type KeySpec struct {
	Enabled  *bool  `json:"enabled" toml:"enabled"`
	RPM      int    `json:"rpm" toml:"rpm"`
	EgressID string `json:"egress_id" toml:"egress_id"`
}

// LoadProviders reads the named TOML file, folds the legacy models spelling
// (string or array) into one form, then decodes the provider tables. The
// normalisation ladder is the legacy _providers one: models string ->
// [string] and empty -> ["*"]; kiro's "auto" id filtered out; absent realm
// defaults to "intl"; every numeric falls back to the legacy default.
func LoadProviders(path string) ([]ProviderConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := toml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	rawProviders, _ := doc["providers"].([]map[string]any)
	if len(rawProviders) == 0 && doc["providers"] != nil {
		// The provider list may decode as []any of tables; fold both shapes.
		if list, ok := doc["providers"].([]any); ok {
			rawProviders = make([]map[string]any, 0, len(list))
			for _, item := range list {
				if table, ok := item.(map[string]any); ok {
					rawProviders = append(rawProviders, table)
				}
			}
		}
	}
	out := make([]ProviderConfig, 0, len(rawProviders))
	for index, table := range rawProviders {
		if value, found := table["models"]; found {
			if text, ok := value.(string); ok {
				table["models"] = []any{text}
			}
		}
		// Legacy default is enabled=true; TOML absence must not become false.
		if _, found := table["enabled"]; !found {
			table["enabled"] = true
		}
		encoded, err := json.Marshal(table)
		if err != nil {
			return nil, fmt.Errorf("providers[%d] invalid: %w", index, err)
		}
		var item ProviderConfig
		if err := json.Unmarshal(encoded, &item); err != nil {
			return nil, fmt.Errorf("providers[%d] invalid: %w", index, err)
		}
		item.normalise()
		out = append(out, item)
	}
	return out, nil
}

// Normalise applies the loader's default ladder to a hand-built config, so
// tests and one-off callers get the same semantics as LoadProviders.
func (c *ProviderConfig) Normalise() { c.normalise() }

func (c *ProviderConfig) normalise() {
	if c.Realm == "" {
		c.Realm = "intl"
	}
	if c.Protocol == "" {
		c.Protocol = "openai"
	}
	if c.Kind == "" {
		c.Kind = "sidecar"
	}
	if c.MaxRPM <= 0 {
		c.MaxRPM = 30
	}
	if c.TimeoutSeconds <= 0 {
		c.TimeoutSeconds = 120.0
	}
	if c.HealthPath == "" {
		c.HealthPath = "/health"
	}
	models := c.Models
	if len(models) == 0 {
		models = []string{"*"}
	}
	// ids that exist only in a client picker, never in the platform API:
	// kiro's "auto" answers 400 from the runtime (legacy measured twice).
	blocked := map[string][]string{"kiro": {"auto"}}[c.Platform]
	filtered := make([]string, 0, len(models))
	for _, model := range models {
		if contains(blocked, model) {
			continue
		}
		filtered = append(filtered, model)
	}
	c.modelPatterns = filtered
}

// MatchesModel implements the legacy matches_model allow-list: exact
// match, "*" catch-all, and trailing "*" prefix match.
func (c *ProviderConfig) MatchesModel(model string) bool {
	for _, pattern := range c.modelPatterns {
		if pattern == "*" {
			return true
		}
		if pattern == model {
			return true
		}
		if strings.HasSuffix(pattern, "*") && strings.HasPrefix(model, strings.TrimSuffix(pattern, "*")) {
			return true
		}
	}
	return false
}

// EnvAPIKeys returns every credential this provider declares — the legacy
// api_key_env spelling resolving at read time, plain api_key fields kept,
// extra api_keys appended in order. Nothing is baked into the config file.
func (c *ProviderConfig) EnvAPIKeys() []string {
	keys := []string{}
	if c.APIKeyEnv != "" {
		if value := os.Getenv(c.APIKeyEnv); value != "" {
			keys = append(keys, value)
		}
	}
	if c.APIKey != "" {
		keys = append(keys, c.APIKey)
	}
	keys = append(keys, c.APIKeys...)
	return keys
}

// Resolve finds the first provider whose allow-list matches the model,
// exactly the legacy routing scan. Disabled providers never match.
func Resolve(providers []ProviderConfig, model string) *ProviderConfig {
	for index := range providers {
		if !providers[index].Enabled {
			continue
		}
		if providers[index].MatchesModel(model) {
			copy := providers[index]
			return &copy
		}
	}
	return nil
}

func contains(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
