package egress

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// SlotStore persists runtime slots (data/egress_slots.json). Config-origin
// slots never pass through here — only runtime ones are saved.
type SlotStore struct {
	path string
	mu   sync.RWMutex
}

// NewSlotStore builds a store over the given path.
func NewSlotStore(path string) *SlotStore {
	return &SlotStore{path: path}
}

// Load reads slots from disk, skipping anything malformed. A bad row is
// dropped rather than raised.
func (s *SlotStore) Load() []EgressSpec {
	s.mu.RLock()
	defer s.mu.RUnlock()
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return nil
	}
	var payload struct {
		Slots []map[string]any `json:"slots"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	out := []EgressSpec{}
	seen := map[string]bool{}
	for _, item := range payload.Slots {
		id, _ := item["id"].(string)
		proxy, _ := item["proxy"].(string)
		localAddress, _ := item["local_address"].(string)
		label, _ := item["label"].(string)
		enabled := true
		if raw, ok := item["enabled"].(bool); ok {
			enabled = raw
		}
		var subscription []string
		if raw, ok := item["subscription"].([]any); ok {
			for _, line := range raw {
				text, _ := line.(string)
				if strings.TrimSpace(text) != "" {
					subscription = append(subscription, text)
				}
			}
		}
		spec, err := NewSpec(id, proxy, localAddress,
			WithLabel(label), WithEnabled(enabled), WithSubscription(subscription),
			WithOrigin("runtime"))
		if err != nil {
			continue
		}
		if seen[spec.ID] {
			continue
		}
		seen[spec.ID] = true
		out = append(out, spec)
	}
	return out
}

// Save persists only runtime-origin specs.
func (s *SlotStore) Save(specs []EgressSpec) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	type row struct {
		ID           string   `json:"id"`
		Proxy        string   `json:"proxy"`
		LocalAddress string   `json:"local_address"`
		Label        string   `json:"label"`
		Enabled      bool     `json:"enabled"`
		Subscription []string `json:"subscription"`
	}
	rows := []row{}
	for _, spec := range specs {
		if spec.Origin != "runtime" {
			continue
		}
		rows = append(rows, row{spec.ID, spec.Proxy, spec.LocalAddress, spec.Label, spec.Enabled, spec.Subscription})
	}
	payload := map[string]any{"slots": rows}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(payload, "", " ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return os.WriteFile(s.path, raw, 0o644)
}

// Describe reports the store's shape.
func (s *SlotStore) Describe() map[string]any {
	return map[string]any{"count": len(s.Load()), "path": s.path}
}
