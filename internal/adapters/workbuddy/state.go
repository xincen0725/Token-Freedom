// Package workbuddy — P8 state-ledger slice: account state that must
// survive a restart (legacy providers/workbuddy_state.py lines 1-310).
//
// The account files belong to the sidecar (read-only here), so this module
// keeps its own small state file beside APIHUB's store, keyed by uid. Only
// facts the upstream or the operator stated are stored — never a guess.
//
// Why it matters: a banned account that comes back after a restart is used
// again, the same device collects another ban, and the pool shrinks one
// account at a time. Cooldowns are deliberately NOT persisted: a rate
// window lasts minutes, and a stale timestamp after a crash would keep a
// healthy account out.
package workbuddy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// StateLock guards read-modify-write of the state file, mirroring the
// module-level threading.Lock in the legacy module.
var StateLock sync.Mutex

// StatePath is the state file beside the account directory:
// data/workbuddy/state.json when accounts live in data/workbuddy/accounts.
func StatePath(accountsDir string) string {
	return filepath.Join(filepath.Dir(accountsDir), "state.json")
}

func readState(path string) map[string]any {
	raw, err := os.ReadFile(path)
	if err != nil {
		return map[string]any{"accounts": map[string]any{}}
	}
	var data map[string]any
	if json.Unmarshal(raw, &data) != nil {
		return map[string]any{"accounts": map[string]any{}}
	}
	if _, ok := data["accounts"].(map[string]any); !ok {
		return map[string]any{"accounts": map[string]any{}}
	}
	return data
}

func writeState(path string, data map[string]any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// LoadState is uid -> stored state; empty when the file is missing or
// broken.
func LoadState(accountsDir string) map[string]map[string]any {
	accounts, _ := readState(StatePath(accountsDir))["accounts"].(map[string]any)
	out := map[string]map[string]any{}
	for uid, value := range accounts {
		if entry, ok := value.(map[string]any); ok {
			out[uid] = entry
		}
	}
	return out
}

// accountEntry returns the mutable entry for uid (creating it in data).
func accountEntry(data map[string]any, uid string) map[string]any {
	accounts, _ := data["accounts"].(map[string]any)
	if accounts == nil {
		accounts = map[string]any{}
		data["accounts"] = accounts
	}
	entry, ok := accounts[uid].(map[string]any)
	if !ok {
		entry = map[string]any{}
		accounts[uid] = entry
	}
	return entry
}

// SetBan remembers an upstream ban until the operator re-enables the
// account. The reason is clipped to 200 characters (leaving the clipped
// value on the record, as the legacy slice does).
func SetBan(accountsDir, uid, reason string) error {
	if len(reason) > 200 {
		reason = reason[:200]
	}
	StateLock.Lock()
	defer StateLock.Unlock()
	path := StatePath(accountsDir)
	data := readState(path)
	entry := accountEntry(data, uid)
	entry["banned"] = reason
	entry["banned_at"] = time.Now().Unix()
	return writeState(path, data)
}

// SetEnabled records the operator's enable/disable choice. Enabling also
// clears a stored ban: the operator's click is the manual override the ban
// was waiting for. Disabling leaves the ban alone — the account is out
// either way, and re-enabling later must not resurrect a ban the operator
// never saw.
func SetEnabled(accountsDir, uid string, enabled bool) error {
	StateLock.Lock()
	defer StateLock.Unlock()
	path := StatePath(accountsDir)
	data := readState(path)
	entry := accountEntry(data, uid)
	entry["enabled"] = enabled
	if enabled {
		delete(entry, "banned")
		delete(entry, "banned_at")
	}
	return writeState(path, data)
}

// SetLabel records the operator's display name, trimmed and clipped to 120
// characters. Kept here rather than in the credential file because
// WorkBuddy's credential files are written by the sidecar, and a field this
// gateway adds there would be dropped on the sidecar's next save. An empty
// label removes the key so the card falls back to its derived name.
func SetLabel(accountsDir, uid, label string) (string, error) {
	cleaned := strings.TrimSpace(label)
	if runes := []rune(cleaned); len(runes) > 120 {
		cleaned = string(runes[:120])
	}
	StateLock.Lock()
	defer StateLock.Unlock()
	path := StatePath(accountsDir)
	data := readState(path)
	entry := accountEntry(data, uid)
	if cleaned != "" {
		entry["label"] = cleaned
	} else {
		delete(entry, "label")
	}
	if err := writeState(path, data); err != nil {
		return "", err
	}
	return cleaned, nil
}

// LabelOf is the stored display name, or empty when none was set.
func LabelOf(accountsDir, uid string) string {
	entry := LoadState(accountsDir)[uid]
	if entry == nil {
		return ""
	}
	text, _ := entry["label"].(string)
	return text
}

// SetEgress records which exit slot this account must leave through. Same
// reason as SetLabel: the credential files belong to the sidecar and it
// drops fields it does not know. An empty value removes the key so the
// account falls back to whatever the credential file declares, which for
// most accounts is nothing at all (= direct, a normal state).
//
// This is a *binding*, not a connection: the slot itself still comes from
// config.toml or the runtime slot overlay, and a binding to a slot that
// does not exist stays an error rather than a silent direct exit.
func SetEgress(accountsDir, uid, egressID string) (string, error) {
	cleaned := strings.TrimSpace(egressID)
	if len(cleaned) > 64 {
		cleaned = cleaned[:64]
	}
	StateLock.Lock()
	defer StateLock.Unlock()
	path := StatePath(accountsDir)
	data := readState(path)
	entry := accountEntry(data, uid)
	if cleaned != "" {
		entry["egress_id"] = cleaned
	} else {
		delete(entry, "egress_id")
	}
	if err := writeState(path, data); err != nil {
		return "", err
	}
	return cleaned, nil
}

// EgressOf is the stored binding, or empty when none was set.
func EgressOf(accountsDir, uid string) string {
	entry := LoadState(accountsDir)[uid]
	if entry == nil {
		return ""
	}
	text, _ := entry["egress_id"].(string)
	return text
}

// SetModelCap remembers that one model's window on one account is spent
// until resetAt.
//
// A 6004 names its own reset wall clock, and that instant outlives the
// process: forgetting it on restart means the new process re-discovers the
// wall by burning a 429 on an account that cannot answer, once per
// account, every time the gateway restarts. (The cooldown, by contrast,
// stays in memory on purpose.)
//
// Expired entries are dropped on write, so the file cannot grow without
// bound and a stale cap can never come back after its window closed.
func SetModelCap(accountsDir, uid, model string, resetAt float64, now float64) error {
	if model == "" || resetAt <= 0 || resetAt <= now {
		return nil
	}
	StateLock.Lock()
	defer StateLock.Unlock()
	path := StatePath(accountsDir)
	data := readState(path)
	entry := accountEntry(data, uid)
	caps, ok := entry["model_caps"].(map[string]any)
	if !ok {
		caps = map[string]any{}
		entry["model_caps"] = caps
	}
	caps[model] = map[string]any{"reset": resetAt, "at": int64(now)}
	for name, raw := range caps {
		value, _ := raw.(map[string]any)
		if value == nil || floatOfW(value["reset"]) <= now {
			delete(caps, name)
		}
	}
	return writeState(path, data)
}

// ModelCaps is model -> reset epoch, for every cap we have a reset instant
// for.
//
// Expired caps are returned too, and that is deliberate: a reset in the
// past is not useless data, it is the *anchor* of the window now in force.
// The request path only needs caps still in force (it compares against now
// itself), but the console needs the instant to know where the current
// window starts — dropping it here made a recovered account fall back to
// a trailing 24 h, which carried the previous window's spend into the new
// one.
func ModelCaps(accountsDir, uid string) map[string]float64 {
	entry := LoadState(accountsDir)[uid]
	if entry == nil {
		return map[string]float64{}
	}
	raw, ok := entry["model_caps"].(map[string]any)
	if !ok {
		return map[string]float64{}
	}
	out := map[string]float64{}
	for model, value := range raw {
		object, _ := value.(map[string]any)
		if object == nil {
			continue
		}
		reset := floatOfW(object["reset"])
		if reset > 0 {
			out[model] = reset
		}
	}
	return out
}

// ClearModelCap drops one cap: a successful request proves the window
// reopened.
func ClearModelCap(accountsDir, uid, model string) error {
	StateLock.Lock()
	defer StateLock.Unlock()
	path := StatePath(accountsDir)
	data := readState(path)
	accounts, _ := data["accounts"].(map[string]any)
	entry, ok := accounts[uid].(map[string]any)
	if !ok {
		return nil
	}
	caps, ok := entry["model_caps"].(map[string]any)
	if !ok {
		return nil
	}
	if _, known := caps[model]; !known {
		return nil
	}
	delete(caps, model)
	if len(caps) == 0 {
		delete(entry, "model_caps")
	}
	return writeState(path, data)
}

// ClearState drops one account's whole record.
func ClearState(accountsDir, uid string) error {
	StateLock.Lock()
	defer StateLock.Unlock()
	path := StatePath(accountsDir)
	data := readState(path)
	accounts, _ := data["accounts"].(map[string]any)
	if _, ok := accounts[uid]; !ok {
		return nil
	}
	delete(accounts, uid)
	return writeState(path, data)
}

// ActivityDay is the local date (YYYY-MM-DD) this account last ran its
// daily activity.
func ActivityDay(accountsDir, uid string) string {
	entry := LoadState(accountsDir)[uid]
	if entry == nil {
		return ""
	}
	value, _ := entry["activity_day"].(string)
	return value
}

// SetActivityDay records the local date the daily activity ran.
func SetActivityDay(accountsDir, uid, day string) error {
	StateLock.Lock()
	defer StateLock.Unlock()
	path := StatePath(accountsDir)
	data := readState(path)
	entry := accountEntry(data, uid)
	entry["activity_day"] = day
	return writeState(path, data)
}

// SetReserveOverride stores the per-account credit floor override.
//
// nil removes the override so the account inherits the platform/global
// value; 0 is a real value meaning "no floor, let it drain to zero"; a
// positive number is the operator's own floor for this account. The three
// cases must stay distinguishable — collapsing 0 into "unset" is how a
// "drain this one" instruction silently turns back into a floor.
func SetReserveOverride(accountsDir, uid string, value *float64) (*float64, error) {
	if value != nil && *value < 0 {
		return nil, &StateError{"reserve_credits_override must not be negative"}
	}
	StateLock.Lock()
	defer StateLock.Unlock()
	path := StatePath(accountsDir)
	data := readState(path)
	entry := accountEntry(data, uid)
	if value == nil {
		delete(entry, "reserve_credits_override")
		if err := writeState(path, data); err != nil {
			return nil, err
		}
		return nil, nil
	}
	entry["reserve_credits_override"] = *value
	if err := writeState(path, data); err != nil {
		return nil, err
	}
	stored := *value
	return &stored, nil
}

// ReserveOverrideOf is the stored override, or nil when this account
// inherits.
func ReserveOverrideOf(accountsDir, uid string) *float64 {
	entry := LoadState(accountsDir)[uid]
	if entry == nil {
		return nil
	}
	raw, ok := entry["reserve_credits_override"]
	if !ok || raw == nil {
		return nil
	}
	value, ok := numberOfW(raw)
	if !ok {
		return nil
	}
	return &value
}

// LoadAccountsWithState is the legacy load_accounts: read every credential
// file, then re-apply the gateway state file's bans, overrides, labels,
// exit bindings, floors and model caps. Bans and operator overrides outlive
// the process; applying them here means every reader (startup, reload,
// tests) sees the same pool.
func LoadAccountsWithState(directory, legacy string, decode func(string) string) []AccountFields {
	rows := LoadAccountRecords(directory, legacy, decode)
	stored := LoadState(directory)
	kept := make([]AccountFields, 0, len(rows))
	for index := range rows {
		entry := stored[rows[index].UID]
		// legacy workbuddy_native.py:823-825: tombstoned uids are hidden.
		if entry != nil && pyTruthyW(entry["removed_at"]) {
			continue
		}
		ApplyStoredState(&rows[index], entry)
		kept = append(kept, rows[index])
	}
	return kept
}

func pyTruthyW(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0
	case int:
		return typed != 0
	}
	return true
}

// StateError is the refusal for an invalid override value.
type StateError struct{ Message string }

func (e *StateError) Error() string { return e.Message }

func numberOfW(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	case json.Number:
		parsed, err := typed.Float64()
		return parsed, err == nil
	}
	return 0, false
}

// MarkRemoved is legacy state.mark_removed: writes removed_at tombstone and
// drops earlier per-account state in one assignment.
func MarkRemoved(accountsDir, uid string) error {
	StateLock.Lock()
	defer StateLock.Unlock()
	data := readState(StatePath(accountsDir))
	accounts, _ := data["accounts"].(map[string]any)
	if accounts == nil {
		accounts = map[string]any{}
		data["accounts"] = accounts
	}
	accounts[uid] = map[string]any{"removed_at": time.Now().Unix()}
	return writeState(StatePath(accountsDir), data)
}

// UnmarkRemoved is legacy state.unmark_removed: lifts the removed_at marker.
func UnmarkRemoved(accountsDir, uid string) error {
	StateLock.Lock()
	defer StateLock.Unlock()
	path := StatePath(accountsDir)
	data := readState(path)
	accounts, _ := data["accounts"].(map[string]any)
	entry, ok := accounts[uid].(map[string]any)
	if !ok {
		return nil
	}
	if _, present := entry["removed_at"]; !present {
		return nil
	}
	delete(entry, "removed_at")
	if len(entry) == 0 {
		delete(accounts, uid)
	}
	return writeState(path, data)
}

// RemovedUids returns uids carrying a truthy removed_at tombstone.
func RemovedUids(accountsDir string) map[string]bool {
	out := map[string]bool{}
	for uid, entry := range LoadState(accountsDir) {
		if pyTruthyW(entry["removed_at"]) {
			out[uid] = true
		}
	}
	return out
}

// SetAutoDisabled is legacy state.set_auto_disabled: enabled=false plus
// auto_disabled reason (<=200 chars) and timestamp.
func SetAutoDisabled(accountsDir, uid, reason string) error {
	runes := []rune(reason)
	if len(runes) > 200 {
		reason = string(runes[:200])
	}
	StateLock.Lock()
	defer StateLock.Unlock()
	path := StatePath(accountsDir)
	data := readState(path)
	entry := accountEntry(data, uid)
	entry["enabled"] = false
	entry["auto_disabled"] = reason
	entry["auto_disabled_at"] = time.Now().Unix()
	return writeState(path, data)
}

// ClearAutoDisabled is legacy state.clear_auto_disabled: returns whether the
// marker was set and cleared.
func ClearAutoDisabled(accountsDir, uid string) bool {
	StateLock.Lock()
	defer StateLock.Unlock()
	path := StatePath(accountsDir)
	data := readState(path)
	entry, ok := data["accounts"].(map[string]any)[uid].(map[string]any)
	if !ok {
		return false
	}
	if _, present := entry["auto_disabled"]; !present {
		return false
	}
	delete(entry, "auto_disabled")
	delete(entry, "auto_disabled_at")
	_ = writeState(path, data)
	return true
}

// ClearAccountState is legacy state.clear(uid): removes the uid entry from
// state.json (account removed/trashed).
func ClearAccountState(accountsDir, uid string) error {
	StateLock.Lock()
	defer StateLock.Unlock()
	path := StatePath(accountsDir)
	data := readState(path)
	accounts, _ := data["accounts"].(map[string]any)
	if accounts != nil {
		delete(accounts, uid)
	}
	return writeState(path, data)
}
