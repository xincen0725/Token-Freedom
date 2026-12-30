package grok_test

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/grok"
	"github.com/xincen0725/token-freedom/internal/core/egress"
)

func exitPool(t *testing.T, specs ...egress.EgressSpec) *egress.Pool {
	t.Helper()
	pool := egress.NewPool()
	for _, spec := range specs {
		if err := pool.AddSpec(spec); err != nil {
			t.Fatalf("add %s: %v", spec.ID, err)
		}
	}
	return pool
}

func exitSpec(t *testing.T, id, proxy string, opts ...egress.SpecOption) egress.EgressSpec {
	t.Helper()
	spec, err := egress.NewSpec(id, proxy, "", opts...)
	if err != nil {
		t.Fatalf("spec %s: %v", id, err)
	}
	return spec
}

// Legacy test_an_account_without_an_exit_inherits_one_from_the_pool,
// test_an_account_with_its_own_exit_keeps_it, test_no_exit_anywhere_still_
// means_direct, test_a_renewal_after_a_first_login_also_uses_the_provider_exit,
// test_a_first_login_uses_the_provider_exit_not_a_direct_connection.
func TestExitForAccountOwnSiblingThenProvider(t *testing.T) {
	inherited := []grok.Account{
		{UID: "with-exit", Proxy: "socks5h://127.0.0.1:10808"},
		{UID: "no-exit"},
	}
	if got := grok.ExitForAccount(inherited[1], inherited, nil, "", ""); got != "socks5h://127.0.0.1:10808" {
		t.Fatalf("inherit from pool: %q", got)
	}
	pinned := []grok.Account{
		{UID: "a", Proxy: "socks5h://127.0.0.1:10808"},
		{UID: "b", Proxy: "http://10.0.0.2:8080"},
	}
	if got := grok.ExitForAccount(pinned[1], pinned, nil, "", ""); got != "http://10.0.0.2:8080" {
		t.Fatalf("own exit must win: %q", got)
	}
	bare := []grok.Account{{UID: "bare"}}
	if got := grok.ExitForAccount(bare[0], bare, nil, "", ""); got != "" {
		t.Fatalf("no exit anywhere must mean direct, got %q", got)
	}
	// A single-account pool has nothing to inherit from: the provider slot is
	// consulted last.
	pool := exitPool(t, exitSpec(t, "hk", "http://127.0.0.1:7890"))
	if got := grok.ExitForAccount(bare[0], bare, pool, "", "test-rt-01"); got != "http://127.0.0.1:7890" {
		t.Fatalf("provider slot: %q", got)
	}
	if got := grok.ExitForAccount(bare[0], bare, pool, "http://127.0.0.1:8888", ""); got != "http://127.0.0.1:8888" {
		t.Fatalf("inline provider proxy: %q", got)
	}
	// An account's own proxy never consults the pool.
	pinnedOne := []grok.Account{{UID: "pinned", Proxy: "http://10.0.0.9:8080"}}
	if got := grok.ExitForAccount(pinnedOne[0], pinnedOne, pool, "", "test-rt-01"); got != "http://10.0.0.9:8080" {
		t.Fatalf("pinned exit: %q", got)
	}
}

// Legacy test_a_dead_slot_name_falls_through_to_a_live_slot_not_to_direct,
// test_a_provider_with_no_egress_at_all_still_takes_a_slot,
// test_a_broken_slot_does_not_block_the_login.
func TestProviderProxyDeadOrMissingSlotFallsToFirstLiveSlot(t *testing.T) {
	pool := exitPool(t,
		exitSpec(t, "off", "socks5://127.0.0.1:1080", egress.WithEnabled(false)),
		exitSpec(t, "hk", "http://127.0.0.1:7890"),
		exitSpec(t, "fr", "socks5://127.0.0.1:17991"),
	)
	cases := []struct {
		name, inline, slot, want string
	}{
		{"named slot", "", "fr", "socks5://127.0.0.1:17991"},
		{"slot hk", "", "hk", "http://127.0.0.1:7890"},
		{"dead slot name", "", "enzonic", "http://127.0.0.1:7890"},
		{"disabled slot", "", "off", "http://127.0.0.1:7890"},
		{"no slot declared", "", "", "http://127.0.0.1:7890"},
		{"inline wins over slot", "http://127.0.0.1:8888", "hk", "http://127.0.0.1:8888"},
	}
	for _, tc := range cases {
		if got := grok.ProviderProxyFor(pool, tc.inline, tc.slot); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
	// No pool wired: only the inline proxy counts.
	if got := grok.ProviderProxyFor(nil, "http://127.0.0.1:8888", "hk"); got != "http://127.0.0.1:8888" {
		t.Errorf("nil pool inline: %q", got)
	}
	if got := grok.ProviderProxyFor(nil, "", "hk"); got != "" {
		t.Errorf("nil pool slot cannot resolve: %q", got)
	}
	empty := egress.NewPool()
	if got := grok.ProviderProxyFor(empty, "", "hk"); got != "" {
		t.Errorf("empty pool: %q", got)
	}
}

// Containers, direct and disabled rows never become the fallback exit.
func TestFirstSlotProxySkipsDirectContainersAndDisabled(t *testing.T) {
	pool := exitPool(t)
	for _, spec := range []egress.EgressSpec{
		egress.DirectSpec(),
		exitSpec(t, "ctx", "", egress.WithSubscription([]string{"https://sub.example/x"})),
		exitSpec(t, "off", "http://127.0.0.1:1080", egress.WithEnabled(false)),
		exitSpec(t, "only", "http://127.0.0.1:7000"),
		exitSpec(t, "later", "http://127.0.0.1:7001"),
	} {
		if err := pool.AddSpec(spec); err != nil && spec.ID != egress.DIRECT {
			t.Fatalf("add %s: %v", spec.ID, err)
		}
	}
	if got := grok.FirstSlotProxy(pool); got != "http://127.0.0.1:7000" {
		t.Fatalf("first slot: %q", got)
	}
	if got := grok.FirstSlotProxy(nil); got != "" {
		t.Fatalf("nil pool: %q", got)
	}
}

func TestClientResolveExitPoolDeclarationThenExitForFallback(t *testing.T) {
	pool := exitPool(t,
		exitSpec(t, "hk", "http://127.0.0.1:7890"),
		exitSpec(t, "local", "", func() egress.SpecOption {
			return func(s *egress.EgressSpec) { s.LocalAddress = "10.0.0.2" }
		}()),
	)
	client := &grok.Client{
		Egress: pool, ProviderProxy: "http://127.0.0.1:8888",
		Siblings: func() []grok.Account {
			return []grok.Account{{UID: "sib", Proxy: "socks5h://127.0.0.1:10808"}}
		},
	}
	if got := client.ResolveExit(grok.Account{UID: "a", EgressID: "hk"}); got.Proxy != "http://127.0.0.1:7890" || got.LocalAddress != "" {
		t.Errorf("slot declaration: %+v", got)
	}
	if got := client.ResolveExit(grok.Account{UID: "a", EgressID: "hk", Proxy: "http://inline:1"}); got.Proxy != "http://inline:1" {
		t.Errorf("inline wins over slot: %+v", got)
	}
	if got := client.ResolveExit(grok.Account{UID: "a", EgressID: "local"}); got.Proxy != "" || got.LocalAddress != "10.0.0.2" {
		t.Errorf("local address slot: %+v", got)
	}
	// Direct is the declared exit when the account declares nothing and the
	// pool resolved it: no sibling inheritance on this path (legacy egress.client).
	if got := client.ResolveExit(grok.Account{UID: "a"}); got.Proxy != "" || got.LocalAddress != "" {
		t.Errorf("undeclared with pool resolves direct: %+v", got)
	}
	// A dead slot fails the pool resolution and falls back to _exit_for:
	// own proxy, then a sibling's, then the provider's.
	if got := client.ResolveExit(grok.Account{UID: "a", EgressID: "gone", Proxy: "http://own:1"}); got.Proxy != "http://own:1" {
		t.Errorf("dead slot with own proxy: %+v", got)
	}
	if got := client.ResolveExit(grok.Account{UID: "a", EgressID: "gone"}); got.Proxy != "socks5h://127.0.0.1:10808" {
		t.Errorf("dead slot inherits sibling: %+v", got)
	}
	// No pool wired: ExitFor is the whole answer.
	bare := &grok.Client{ProviderProxy: "http://127.0.0.1:8888"}
	if got := bare.ResolveExit(grok.Account{UID: "a"}); got.Proxy != "http://127.0.0.1:8888" {
		t.Errorf("no pool inherits provider proxy: %+v", got)
	}
}

func TestHTTPTransportProxyRoutesOrPassesDirectIgnoringEnvironment(t *testing.T) {
	var mu sync.Mutex
	seen := []string{}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.String())
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("via-proxy"))
	}))
	defer proxy.Close()
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("direct-ok"))
	}))
	defer direct.Close()
	// The environment names a dead proxy: neither path may consult it.
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "")

	through := &grok.HTTPTransport{Proxy: proxy.URL}
	reply, err := through.Do("POST", "http://grok.invalid/v1/responses", map[string]string{"content-type": "application/json"}, []byte("{}"))
	if err != nil {
		t.Fatalf("proxied round trip: %v", err)
	}
	if string(reply.Body) != "via-proxy" {
		t.Fatalf("proxied body: %q", reply.Body)
	}
	mu.Lock()
	recorded := append([]string{}, seen...)
	mu.Unlock()
	if len(recorded) != 1 || recorded[0] != "POST http://grok.invalid/v1/responses" {
		t.Fatalf("proxy saw: %v", recorded)
	}
	plain := &grok.HTTPTransport{}
	reply, err = plain.Do("GET", direct.URL, nil, nil)
	if err != nil {
		t.Fatalf("direct round trip: %v", err)
	}
	if string(reply.Body) != "direct-ok" {
		t.Fatalf("direct body: %q", reply.Body)
	}
}

func TestHTTPTransportClientCarriesLocalAddressDialer(t *testing.T) {
	transport := &grok.HTTPTransport{LocalAddress: "127.0.0.1"}
	client := transport.Client()
	inner, ok := client.Transport.(*http.Transport)
	if !ok || inner.DialContext == nil {
		t.Fatalf("local address must install a source-IP dialer: %#v", client.Transport)
	}
	if other, ok := (&grok.HTTPTransport{}).Client().Transport.(*http.Transport); !ok || other.DialContext != nil {
		t.Fatalf("no local address must keep the default dialer")
	}
}

func TestPoolDispatcherExitForUsesLiveSiblingsAndProvider(t *testing.T) {
	pool := exitPool(t, exitSpec(t, "fr", "socks5://127.0.0.1:17991"))
	one := dispatchAccount("p1")
	one.Proxy = "socks5h://127.0.0.1:10808"
	two := dispatchAccount("p2")
	dispatcher, _ := newDispatcher(t, one, two)
	dispatcher.Egress = pool
	if got := dispatcher.ExitFor(mustLive(t, dispatcher, "p2")); got.Proxy != "socks5h://127.0.0.1:10808" {
		t.Fatalf("sibling inheritance: %+v", got)
	}
	if got := dispatcher.ExitFor(mustLive(t, dispatcher, "p1")); got.Proxy != "socks5h://127.0.0.1:10808" {
		t.Fatalf("own exit: %+v", got)
	}
	lonely, _ := newDispatcher(t, dispatchAccount("only"))
	lonely.Egress = pool
	lonely.ProviderEgressID = "fr"
	if got := lonely.ExitFor(mustLive(t, lonely, "only")); got.Proxy != "socks5://127.0.0.1:17991" {
		t.Fatalf("provider slot: %+v", got)
	}
}

func mustLive(t *testing.T, dispatcher *grok.PoolDispatcher, uid string) *grok.Account {
	t.Helper()
	for _, account := range dispatcher.Accounts() {
		if account.UID == uid {
			return account
		}
	}
	t.Fatalf("account %s not live", uid)
	return nil
}
