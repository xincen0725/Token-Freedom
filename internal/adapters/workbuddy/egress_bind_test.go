// Package workbuddy — P8 egress-slot tests. The two legacy cases are
// test_workbuddy_stability.py lines 122-162 (account egress used when
// declared; an unknown slot is an error, not a direct fallback); the rest
// cover set_account_egress lines 2593-2626.
package workbuddy_test

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/core/egress"
)

func poolWith(t *testing.T, specs ...egress.EgressSpec) *egress.Pool {
	t.Helper()
	pool := egress.NewPool()
	for _, spec := range specs {
		if err := pool.AddSpec(spec); err != nil {
			t.Fatalf("add spec: %v", err)
		}
	}
	return pool
}

// The legacy case: an account with a declared slot leaves through it.
func TestAccountEgressIsUsedWhenDeclared(t *testing.T) {
	pool := poolWith(t, mustSpec(t, "sg-01", "http://127.0.0.1:1080"))
	resolved, err := workbuddy.ResolveAccountEgress(pool, "sg-01", "")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if resolved.Direct || resolved.Spec.ID != "sg-01" || resolved.Spec.Proxy != "http://127.0.0.1:1080" {
		t.Fatalf("resolved = %+v", resolved)
	}
}

// The legacy case: a slot the pool cannot honour is an error, never a
// silent direct fallback — a fallback would put two supposedly isolated
// accounts on the same IP.
func TestUnknownEgressIsAnErrorNotADirectFallback(t *testing.T) {
	pool := poolWith(t)
	resolved, err := workbuddy.ResolveAccountEgress(pool, "ghost", "")
	if err == nil {
		t.Fatalf("resolved = %+v, want an error", resolved)
	}
	egressErr, ok := err.(*workbuddy.EgressError)
	if !ok || egressErr.Code != "egress_unavailable" {
		t.Fatalf("error = %v (%T), want egress_unavailable", err, err)
	}
	if !strings.Contains(egressErr.Message, "出口不可用") {
		t.Fatalf("message = %q", egressErr.Message)
	}
	// Same for a disabled slot.
	disabled := mustSpec(t, "off-slot", "http://127.0.0.1:1080", func(s *egress.EgressSpec) { s.Enabled = false })
	pool = poolWith(t, disabled)
	if _, err := workbuddy.ResolveAccountEgress(pool, "off-slot", ""); err == nil {
		t.Fatal("a disabled slot resolved")
	}
}

// No declaration means direct, and that is a normal state.
func TestNoDeclarationMeansDirect(t *testing.T) {
	pool := poolWith(t)
	resolved, err := workbuddy.ResolveAccountEgress(pool, "", "")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if !resolved.Direct {
		t.Fatalf("resolved = %+v, want direct", resolved)
	}
	if resolved.Spec.ID != egress.DIRECT {
		t.Fatalf("spec id = %q, want direct", resolved.Spec.ID)
	}
	// "direct" spelled out is the same absence.
	resolved, err = workbuddy.ResolveAccountEgress(pool, egress.DIRECT, "")
	if err != nil || !resolved.Direct {
		t.Fatalf("resolved = %+v err=%v, want direct", resolved, err)
	}
}

// An inline proxy wins over the slot, exactly as the pool's Resolve says.
func TestAnInlineProxyWinsOverTheSlot(t *testing.T) {
	pool := poolWith(t, mustSpec(t, "sg-01", "http://127.0.0.1:1080"))
	resolved, err := workbuddy.ResolveAccountEgress(pool, "sg-01", "http://127.0.0.1:2080")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if resolved.Spec.Proxy != "http://127.0.0.1:2080" {
		t.Fatalf("proxy = %q, want the inline one", resolved.Spec.Proxy)
	}
}

// With no pool configured a declared slot still cannot be honoured, while
// nothing declared is direct.
func TestNoPoolConfiguredStillRefusesADeclaredSlot(t *testing.T) {
	if _, err := workbuddy.ResolveAccountEgress(nil, "sg-01", ""); err == nil {
		t.Fatal("a declared slot resolved with no pool")
	}
	resolved, err := workbuddy.ResolveAccountEgress(nil, "", "")
	if err != nil || !resolved.Direct {
		t.Fatalf("resolved = %+v err=%v, want direct", resolved, err)
	}
	// An inline proxy needs no pool at all.
	resolved, err = workbuddy.ResolveAccountEgress(nil, "", "http://127.0.0.1:2080")
	if err != nil || resolved.Spec.Proxy != "http://127.0.0.1:2080" {
		t.Fatalf("resolved = %+v err=%v", resolved, err)
	}
}

// Binding a known enabled slot writes it to the state file and reports it.
func TestBindAccountEgressWritesTheBinding(t *testing.T) {
	dir := accountsDir(t)
	pool := poolWith(t, mustSpec(t, "sg-01", "http://127.0.0.1:1080"))
	binding, err := workbuddy.BindAccountEgress(dir, pool, "acct", " sg-01 ")
	if err != nil {
		t.Fatalf("bind: %v", err)
	}
	if !binding.OK || binding.EgressID != "sg-01" || binding.AccountID != "acct" {
		t.Fatalf("binding = %+v", binding)
	}
	if binding.Message != "已绑定出口槽 sg-01" {
		t.Fatalf("message = %q", binding.Message)
	}
	if got := workbuddy.EgressOf(dir, "acct"); got != "sg-01" {
		t.Fatalf("stored = %q", got)
	}
}

// Binding "direct" or the empty string unbinds.
func TestBindAccountEgressTreatsDirectAsUnbind(t *testing.T) {
	dir := accountsDir(t)
	pool := poolWith(t, mustSpec(t, "sg-01", "http://127.0.0.1:1080"))
	if _, err := workbuddy.BindAccountEgress(dir, pool, "acct", "sg-01"); err != nil {
		t.Fatalf("bind: %v", err)
	}
	for _, spelling := range []string{"direct", "DIRECT", "  ", ""} {
		binding, err := workbuddy.BindAccountEgress(dir, pool, "acct", spelling)
		if err != nil {
			t.Fatalf("unbind %q: %v", spelling, err)
		}
		if !binding.OK || binding.EgressID != "" || binding.Message != "已改为直连" {
			t.Fatalf("unbind %q = %+v", spelling, binding)
		}
		if got := workbuddy.EgressOf(dir, "acct"); got != "" {
			t.Fatalf("after unbind %q stored = %q", spelling, got)
		}
	}
}

// A typo is a console error, not a per-request failure later.
func TestBindAccountEgressRefusesAnUnknownSlot(t *testing.T) {
	dir := accountsDir(t)
	pool := poolWith(t)
	_, err := workbuddy.BindAccountEgress(dir, pool, "acct", "sgg-01")
	if err == nil {
		t.Fatal("an unknown slot was accepted")
	}
	egressErr, ok := err.(*workbuddy.EgressError)
	if !ok || egressErr.Code != "egress_slot_unknown" {
		t.Fatalf("error = %v, want egress_slot_unknown", err)
	}
	if !strings.Contains(egressErr.Message, "'sgg-01'") {
		t.Fatalf("message = %q", egressErr.Message)
	}
	if got := workbuddy.EgressOf(dir, "acct"); got != "" {
		t.Fatalf("a refused binding was stored: %q", got)
	}
}

// A disabled slot is refused with its own code.
func TestBindAccountEgressRefusesADisabledSlot(t *testing.T) {
	dir := accountsDir(t)
	pool := poolWith(t, mustSpec(t, "off-slot", "http://127.0.0.1:1080", func(s *egress.EgressSpec) { s.Enabled = false }))
	_, err := workbuddy.BindAccountEgress(dir, pool, "acct", "off-slot")
	if err == nil {
		t.Fatal("a disabled slot was accepted")
	}
	egressErr, ok := err.(*workbuddy.EgressError)
	if !ok || egressErr.Code != "egress_slot_disabled" {
		t.Fatalf("error = %v, want egress_slot_disabled", err)
	}
	if got := workbuddy.EgressOf(dir, "acct"); got != "" {
		t.Fatalf("a refused binding was stored: %q", got)
	}
}

// With no pool configured any non-empty slot is unknown.
func TestBindAccountEgressWithoutAPoolRefusesSlots(t *testing.T) {
	dir := accountsDir(t)
	_, err := workbuddy.BindAccountEgress(dir, nil, "acct", "sg-01")
	if err == nil {
		t.Fatal("a slot bound without a pool")
	}
	// Unbinding still works: it asks nothing of the pool.
	binding, err := workbuddy.BindAccountEgress(dir, nil, "acct", "direct")
	if err != nil || !binding.OK || binding.EgressID != "" {
		t.Fatalf("unbind = %+v err=%v", binding, err)
	}
}

// A slot whose catalog implements only Get is enough — the interface is
// deliberately small.
func TestABareGetCatalogSatisfiesTheBinding(t *testing.T) {
	dir := accountsDir(t)
	catalog := fakeCatalog{spec: mustSpec(t, "only", "http://127.0.0.1:1080")}
	binding, err := workbuddy.BindAccountEgress(dir, catalog, "acct", "only")
	if err != nil || binding.EgressID != "only" {
		t.Fatalf("binding = %+v err=%v", binding, err)
	}
}

type fakeCatalog struct{ spec egress.EgressSpec }

func (c fakeCatalog) Get(egressID string) (egress.EgressSpec, bool) {
	if egressID == c.spec.ID {
		return c.spec, true
	}
	return egress.EgressSpec{}, false
}

func mustSpec(t *testing.T, id, proxy string, opts ...func(*egress.EgressSpec)) egress.EgressSpec {
	t.Helper()
	spec, err := egress.NewSpec(id, proxy, "")
	if err != nil {
		t.Fatalf("spec %q: %v", id, err)
	}
	for _, opt := range opts {
		opt(&spec)
	}
	return spec
}
