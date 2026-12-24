package scheduler

// ProviderCooldowns ports the legacy providers/cooldown.py gate: provider
// granularity pauses with model-scoped narrows for quota walls and NYCF
// degraded functions.
import (
	"sort"
	"strings"
	"sync"
	"time"
)

type FailureDecision struct {
	ErrorClass      string
	Action          string
	Code            string
	ContractError   bool
	CooldownSeconds *float64
	ResetAt         *float64
}

type ProviderCooldowns struct {
	mu          sync.Mutex
	until       map[string]time.Time
	reason      map[string]string
	errorClass  map[string]string
	modelUntil  map[string]map[string]time.Time
	modelReason map[string]map[string]string
	nowFn       func() time.Time
	policy      CooldownPolicy
	authSeconds int
	authConfirm int
	// Auth strikes live inside the gate instance (legacy used a module-level
	// dict cleared between tests; Go must not hold global state).
	authStrikes map[string]float64
}

func NewProviderCooldowns(nowFn func() time.Time, policy CooldownPolicy, authSeconds, authConfirmSeconds int) *ProviderCooldowns {
	if nowFn == nil {
		nowFn = time.Now
	}
	return &ProviderCooldowns{
		until: map[string]time.Time{}, reason: map[string]string{},
		errorClass:  map[string]string{},
		modelUntil:  map[string]map[string]time.Time{},
		modelReason: map[string]map[string]string{},
		nowFn:       nowFn, policy: policy, authSeconds: authSeconds, authConfirm: authConfirmSeconds,
		authStrikes: map[string]float64{},
	}
}

// noteAuthStrike records one provider-scope auth failure and returns the
// strikes inside the confirmation window (instance-local, mirroring legacy
// note_auth_failure with the provider-shaped key).
func (p *ProviderCooldowns) noteAuthStrike(providerID string, moment time.Time) int {
	now := float64(moment.Unix())
	last, ok := p.authStrikes[providerID]
	strikes := 1
	if ok && now-last <= AuthConfirmWindowSeconds {
		strikes = 2
	}
	p.authStrikes[providerID] = now
	return strikes
}

// IsCooling answer whether this provider (or this model on it) is paused.
func (p *ProviderCooldowns) IsCooling(providerID, model string, now *time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	moment := p.moment(now)
	if p.providerPaused(providerID, moment) {
		return true
	}
	return p.modelPaused(providerID, model, moment)
}

func (p *ProviderCooldowns) moment(explicit *time.Time) time.Time {
	if explicit != nil {
		return *explicit
	}
	return p.nowFn()
}

func (p *ProviderCooldowns) providerPaused(providerID string, moment time.Time) bool {
	until, ok := p.until[providerID]
	if !ok {
		return false
	}
	if !until.After(moment) {
		p.cleanup(providerID)
		return false
	}
	return true
}

func (p *ProviderCooldowns) cleanup(providerID string) {
	delete(p.until, providerID)
	delete(p.reason, providerID)
	delete(p.errorClass, providerID)
}

func (p *ProviderCooldowns) modelPaused(providerID, model string, moment time.Time) bool {
	name := strings.TrimSpace(model)
	if name == "" {
		return false
	}
	table := p.modelUntil[providerID]
	if table == nil {
		return false
	}
	until, ok := table[name]
	if !ok {
		return false
	}
	if !until.After(moment) {
		delete(table, name)
		reasons := p.modelReason[providerID]
		if reasons != nil {
			delete(reasons, name)
		}
		if len(table) == 0 {
			delete(p.modelUntil, providerID)
			delete(p.modelReason, providerID)
		}
		return false
	}
	return true
}

func (p *ProviderCooldowns) ModelUntil(providerID, model string) *time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	table := p.modelUntil[providerID]
	if table == nil {
		return nil
	}
	until, ok := table[strings.TrimSpace(model)]
	if !ok {
		return nil
	}
	return &until
}

func (p *ProviderCooldowns) ModelSnapshot(providerID string) map[string]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	moment := p.nowFn()
	table := p.modelUntil[providerID]
	out := map[string]string{}
	keys := make([]string, 0, len(table))
	for model := range table {
		keys = append(keys, model)
	}
	sort.Strings(keys)
	for _, model := range keys {
		if table[model].After(moment) {
			out[model] = table[model].Format(time.RFC3339)
		}
	}
	return out
}

// Now returns the gate's own clock (legacy ProviderCooldowns.now): the code
// that renders a cooldown into Retry-After subtracts against the same clock
// that armed it, never a fresh wall clock.
func (p *ProviderCooldowns) Now() time.Time {
	return p.nowFn()
}

// ProviderPaused reports whether the provider-wide pause (not a model-scoped
// one) is active, without the cleanup side effect of IsCooling.
func (p *ProviderCooldowns) ProviderPaused(providerID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.providerPaused(providerID, p.nowFn())
}

func (p *ProviderCooldowns) Until(providerID string) *time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	if until, ok := p.until[providerID]; ok {
		return &until
	}
	return nil
}

func (p *ProviderCooldowns) Mark(providerID string, decision FailureDecision, now *time.Time, model string) *time.Time {
	if decision.ContractError || decision.Action == "none" {
		return nil
	}
	moment := p.moment(now)
	p.mu.Lock()
	defer p.mu.Unlock()

	var until time.Time
	switch decision.Action {
	case "ban_account":
		seconds := 1800.0
		if decision.CooldownSeconds != nil {
			seconds = *decision.CooldownSeconds
		}
		until = moment.Add(time.Duration(seconds) * time.Second)
	case "disable_account":
		strikes := p.noteAuthStrike(providerID, moment)
		seconds := p.authSeconds
		if strikes >= AuthStrikesToDisable {
			seconds = p.authConfirm
		}
		until = moment.Add(time.Duration(seconds) * time.Second)
	case "quota_reset":
		if decision.ResetAt != nil {
			until = time.Unix(int64(*decision.ResetAt), 0).UTC()
		} else {
			reset := p.policy.Until("quota_exhausted", moment)
			if reset == nil {
				return nil
			}
			until = *reset
		}
		if !until.After(moment) {
			return nil
		}
	default:
		if decision.CooldownSeconds == nil {
			return nil
		}
		until = moment.Add(time.Duration(*decision.CooldownSeconds) * time.Second)
	}

	name := strings.TrimSpace(model)
	if name != "" && (decision.Action == "quota_reset" || decision.Code == "function_degraded") {
		if p.modelUntil[providerID] == nil {
			p.modelUntil[providerID] = map[string]time.Time{}
		}
		if p.modelReason[providerID] == nil {
			p.modelReason[providerID] = map[string]string{}
		}
		p.modelUntil[providerID][name] = until
		p.modelReason[providerID][name] = decision.Code
		return &until
	}
	p.until[providerID] = until
	return &until
}

func (p *ProviderCooldowns) NoteReason(providerID, reason string, errorClass *string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reason[providerID] = reason
	if errorClass != nil {
		p.errorClass[providerID] = *errorClass
	}
}

func (p *ProviderCooldowns) Reason(providerID string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.reason[providerID]
}

func (p *ProviderCooldowns) ErrorClass(providerID string) *string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if class, ok := p.errorClass[providerID]; ok {
		return &class
	}
	return nil
}

func (p *ProviderCooldowns) Reasons() map[string]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	moment := p.nowFn()
	out := map[string]string{}
	for providerID, until := range p.until {
		if until.After(moment) {
			out[providerID] = p.reason[providerID]
		}
	}
	return out
}

func (p *ProviderCooldowns) Clear(providerID *string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if providerID == nil {
		p.until = map[string]time.Time{}
		p.reason = map[string]string{}
		p.errorClass = map[string]string{}
		return
	}
	p.cleanup(*providerID)
}

func (p *ProviderCooldowns) Snapshot() map[string]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	moment := p.nowFn()
	active := map[string]string{}
	keys := make([]string, 0, len(p.until))
	for providerID := range p.until {
		keys = append(keys, providerID)
	}
	sort.Strings(keys)
	for _, providerID := range keys {
		if p.until[providerID].After(moment) {
			active[providerID] = p.until[providerID].Format(time.RFC3339)
		}
	}
	return active
}
