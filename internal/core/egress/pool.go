package egress

import (
	"sort"
	"strings"
	"sync"
)

// Pool resolves account declarations to exits. The client-carrying parts of
// legacy EgressPool are outside this core package (Go's http wiring belongs
// to the P2 #5 sidecar module); the registry, resolution, validation,
// last-known-good and subscription-container bookkeeping are here.
type Pool struct {
	mu    sync.Mutex
	specs map[string]EgressSpec
	// order keeps registration order (legacy dict insertion order): All
	// and the first-slot fallback must be stable across restarts.
	order []string
	// last-known-good stamps, keyed by exit content (proxy, local_address)
	// rather than spec identity, so inline exits survive rotation.
	ready map[[2]string]float64
}

// NewPool builds an empty pool (legacy took an iterable of specs).
func NewPool() *Pool {
	return &Pool{specs: map[string]EgressSpec{}, order: []string{}, ready: map[[2]string]float64{}}
}

// AddSpec registers one slot; duplicate ids are an error.
func (p *Pool) AddSpec(spec EgressSpec) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, exists := p.specs[spec.ID]; exists {
		return egressErrf("duplicate egress id: %q", spec.ID)
	}
	p.specs[spec.ID] = spec
	p.order = append(p.order, spec.ID)
	return nil
}

// IsContainer reports whether the slot is a subscription container.
func (p *Pool) IsContainer(slot string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	spec, ok := p.specs[slot]
	return ok && len(spec.Subscription) > 0 && spec.Proxy == ""
}

// Len counts registered slots.
func (p *Pool) Len() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.specs)
}

// Upsert registers or replaces one slot at runtime. Replacing a config-origin
// slot is refused (rotating keeps the id so bound accounts follow it, but the
// file owns its own).
func (p *Pool) Upsert(spec EgressSpec) (EgressSpec, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if previous, ok := p.specs[spec.ID]; ok && previous.Origin == "config" {
		return EgressSpec{}, egressErrf(
			"出口槽 %q 来自 config.toml，不能在控制台改；请改配置文件，或另建一个槽", spec.ID)
	}
	if _, exists := p.specs[spec.ID]; !exists {
		p.order = append(p.order, spec.ID)
	}
	p.specs[spec.ID] = spec
	return spec, nil
}

// Remove drops a runtime slot; a config slot is refused, not hidden. A
// container's children go with it.
func (p *Pool) Remove(egressID string) (bool, error) {
	slot := strings.TrimSpace(egressID)
	p.mu.Lock()
	defer p.mu.Unlock()
	spec, ok := p.specs[slot]
	if !ok {
		return false, nil
	}
	if spec.Origin == "config" {
		return false, egressErrf("出口槽 %q 来自 config.toml，不能在控制台删除", slot)
	}
	delete(p.specs, slot)
	for childID, child := range p.specs {
		if child.Parent == slot {
			delete(p.specs, childID)
		}
	}
	kept := p.order[:0]
	for _, id := range p.order {
		if _, ok := p.specs[id]; ok {
			kept = append(kept, id)
		}
	}
	p.order = kept
	return true, nil
}

// All lists registered slots in registration order (legacy dict insertion
// order).
func (p *Pool) All() []EgressSpec {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]EgressSpec, 0, len(p.order))
	for _, id := range p.order {
		if spec, ok := p.specs[id]; ok {
			out = append(out, spec)
		}
	}
	return out
}

// Get returns one slot or ("", false).
func (p *Pool) Get(egressID string) (EgressSpec, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	spec, ok := p.specs[strings.TrimSpace(egressID)]
	return spec, ok
}

// Resolve turns an account declaration into an exit spec. An inline proxy
// wins over the slot; an unknown or disabled slot is an error, never a
// silent fallback to direct.
func (p *Pool) Resolve(egressID, proxy string) (EgressSpec, error) {
	inline := strings.TrimSpace(proxy)
	slot := strings.TrimSpace(egressID)
	if inline != "" {
		return NewSpec(slotOr(slot, "inline"), inline, "")
	}
	if slot == "" || slot == DIRECT {
		return DirectSpec(), nil
	}
	p.mu.Lock()
	spec, ok := p.specs[slot]
	p.mu.Unlock()
	if !ok {
		return EgressSpec{}, egressErrf(
			"account declares egress_id %q but no [[egress]] slot with that id is configured; refusing to fall back to direct", slot)
	}
	if !spec.Enabled {
		return EgressSpec{}, egressErrf("egress slot %q is disabled", slot)
	}
	if len(spec.Subscription) > 0 && spec.Proxy == "" {
		return EgressSpec{}, egressErrf(
			"egress slot %q is a subscription container; point the account at one of its exits (%s#1 …) instead", slot, slot)
	}
	return spec, nil
}

func slotOr(slot, fallback string) string {
	if slot == "" {
		return fallback
	}
	return slot
}

// exitKey is the content identity of an exit.
func exitKey(spec EgressSpec) [2]string { return [2]string{spec.Proxy, spec.LocalAddress} }

// PushReady records that spec answered just now.
func (p *Pool) PushReady(spec EgressSpec, now *float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	stamp := 0.0
	if now != nil {
		stamp = *now
	}
	p.ready[exitKey(spec)] = stamp
}

// TreatedAt answers the last-known-good stamp, 0 if never heard.
func (p *Pool) TreatedAt(spec EgressSpec) float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ready[exitKey(spec)]
}

// OrderExits sorts candidates, recently-proven first; unproven keep order.
func (p *Pool) OrderExits(candidates []EgressSpec) []EgressSpec {
	p.mu.Lock()
	stamps := make(map[[2]string]float64, len(candidates))
	for _, spec := range candidates {
		key := exitKey(spec)
		stamps[key] = p.ready[key]
	}
	p.mu.Unlock()
	out := append([]EgressSpec{}, candidates...)
	sort.SliceStable(out, func(i, j int) bool {
		return stamps[exitKey(out[i])] > stamps[exitKey(out[j])]
	})
	return out
}

// ValidateAccounts resolves every account's declaration and returns the
// problem list. Callers disable the account with that text (legacy wrote the
// flags themselves; the core reports the verdict).
func (p *Pool) ValidateAccounts(accounts []AccountExit) []string {
	problems := []string{}
	for _, account := range accounts {
		if _, err := p.Resolve(account.EgressID, account.Proxy); err != nil {
			label := account.Name
			problems = append(problems, label+": "+err.Error())
		}
	}
	return problems
}

// AccountExit is the exit-facing view of one account.
type AccountExit struct {
	EgressID string
	Proxy    string
	Name     string
}

// Describe renders the console-facing table (direct first, then slots).
func (p *Pool) Describe() []map[string]any {
	rows := []map[string]any{{
		"id": DIRECT, "label": "直连（宿主地址，默认）", "enabled": true,
		"direct": true, "proxy": "", "local_address": "",
	}}
	for _, spec := range p.All() {
		rows = append(rows, spec.Describe())
	}
	return rows
}

// extractIP pulls the address out of an echo-service reply (plain text, JSON
// {"ip"/"origin"/"query"}, or prose). Never crashes.
func ExtractIP(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	if strings.HasPrefix(text, "{") {
		if data, ok := parseJSONMap(text); ok {
			for _, key := range []string{"ip", "origin", "query"} {
				if value, ok := data[key].(string); ok && strings.TrimSpace(value) != "" {
					text = strings.TrimSpace(value)
					break
				}
			}
		}
	}
	if match := ipv4Re.FindString(text); match != "" {
		return match
	}
	if match := ipv6Re.FindString(text); match != "" {
		return match
	}
	line := strings.SplitN(text, "\n", 2)[0]
	line = strings.TrimSpace(line)
	if len(line) > 64 {
		line = line[:64]
	}
	return line
}
