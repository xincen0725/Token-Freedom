package egress

import (
	"fmt"
	"os"
	"strings"

	"github.com/BurntSushi/toml"
)

// ConfigError is the legacy ConfigError raised for a malformed [[egress]]
// table list.
type ConfigError struct{ msg string }

func (e *ConfigError) Error() string { return e.msg }

func configErrf(format string, args ...any) error {
	return &ConfigError{msg: fmt.Sprintf(format, args...)}
}

// subscriptionLines is legacy _as_tuple for the subscription field: a
// comma-separated string, a list of strings, or absent.
func subscriptionLines(value any, name string) ([]string, error) {
	if value == nil {
		return nil, nil
	}
	switch typed := value.(type) {
	case string:
		out := []string{}
		for _, item := range strings.Split(typed, ",") {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out, nil
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if trimmed := strings.TrimSpace(fmt.Sprint(item)); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out, nil
	case []string:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out, nil
	}
	return nil, configErrf("%s must be a string or a list of strings", name)
}

func anyString(value any) string {
	if value == nil {
		return ""
	}
	return fmt.Sprint(value)
}

// LoadConfigSlots reads the [[egress]] tables of a config.toml (legacy
// config.py _egress). A missing file is an empty list; a malformed table is
// an error naming its index.
func LoadConfigSlots(path string) ([]EgressSpec, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return []EgressSpec{}, nil
		}
		return nil, err
	}
	var doc map[string]any
	if err := toml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	value, present := doc["egress"]
	if !present || value == nil {
		return []EgressSpec{}, nil
	}
	items, ok := value.([]map[string]any)
	if !ok {
		list, isList := value.([]any)
		if !isList {
			return nil, configErrf("egress must be an array of tables")
		}
		items = make([]map[string]any, 0, len(list))
		for _, item := range list {
			table, isTable := item.(map[string]any)
			if !isTable {
				return nil, configErrf("egress[%d] must be a table", len(items))
			}
			items = append(items, table)
		}
	}
	slots := make([]EgressSpec, 0, len(items))
	seen := map[string]bool{}
	for index, item := range items {
		enabled := true
		if flag, found := item["enabled"]; found {
			if parsed, isBool := flag.(bool); isBool {
				enabled = parsed
			}
		}
		subscription, subErr := subscriptionLines(item["subscription"], fmt.Sprintf("egress[%d].subscription", index))
		if subErr != nil {
			return nil, subErr
		}
		spec, specErr := NewSpec(
			anyString(item["id"]),
			anyString(item["proxy"]),
			anyString(item["local_address"]),
			WithLabel(anyString(item["label"])),
			WithEnabled(enabled),
			WithSubscription(subscription),
			WithOrigin("config"),
		)
		if specErr != nil {
			return nil, configErrf("egress[%d] invalid: %v", index, specErr)
		}
		if seen[spec.ID] {
			return nil, configErrf("egress[%d] duplicates id %q", index, spec.ID)
		}
		seen[spec.ID] = true
		slots = append(slots, spec)
	}
	return slots, nil
}

// BuildPool is the legacy app startup order: config slots first, then the
// runtime slots of egress_slots.json (upserted; config-origin ids refuse
// replacement and are skipped with the returned warning list).
func BuildPool(configPath, runtimeSlotsPath string) (*Pool, []string, error) {
	pool := NewPool()
	configSlots, err := LoadConfigSlots(configPath)
	if err != nil {
		return nil, nil, err
	}
	for _, spec := range configSlots {
		if addErr := pool.AddSpec(spec); addErr != nil {
			return nil, nil, addErr
		}
	}
	warnings := []string{}
	if strings.TrimSpace(runtimeSlotsPath) != "" {
		for _, spec := range NewSlotStore(runtimeSlotsPath).Load() {
			if _, upsertErr := pool.Upsert(spec); upsertErr != nil {
				warnings = append(warnings, fmt.Sprintf("runtime egress slot %s skipped: %v", spec.ID, upsertErr))
			}
		}
	}
	return pool, warnings, nil
}
