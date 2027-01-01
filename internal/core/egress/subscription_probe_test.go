package egress_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/egress"
)

func withProbeURL(t *testing.T, url string) {
	t.Helper()
	previous := egress.ProbeURL
	egress.ProbeURL = url
	t.Cleanup(func() { egress.ProbeURL = previous })
}

// TestExpandSubscriptionsFetchesRegistersAndPrunes: a container's inline
// share links and a downloaded subscription become "<id>#n" runtime children
// (dialable entries only), skipped nodes and line errors land in the report,
// stale children are pruned on re-expansion while a renamed/disabled node
// keeps its overrides, and an empty expansion registers nothing.
func TestExpandSubscriptionsFetchesRegistersAndPrunes(t *testing.T) {
	var mu sync.Mutex
	served := "http://10.0.0.1:3128#node-a\nsocks5://10.0.0.2:1080\nss://YWVzLTEyOC1nY206cGFzcw==@9.9.9.9:443#ss-node\n"
	hits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sub":
			mu.Lock()
			hits++
			body := served
			mu.Unlock()
			_, _ = w.Write([]byte(body))
		case "/forced":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	pool := egress.NewPool()
	air, err := egress.NewSpec("air", "", "", egress.WithSubscription([]string{
		"socks5://10.0.0.3:1080#inline-node",
		"ss://YWVzLTEyOC1nY206cGFzcw==@9.9.9.9:443#inline-ss",
		server.URL + "/sub",
		"sub:" + server.URL + "/forced",
	}))
	if err != nil {
		t.Fatal(err)
	}
	second, err := egress.NewSpec("second", "", "", egress.WithSubscription([]string{"http://u:p@1.2.3.4:8080#web"}))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := egress.NewSpec("plain", "http://127.0.0.1:3128", "", egress.WithLabel("plain exit"))
	if err != nil {
		t.Fatal(err)
	}
	for _, spec := range []egress.EgressSpec{air, second, plain} {
		if err := pool.AddSpec(spec); err != nil {
			t.Fatal(err)
		}
	}

	report := pool.ExpandSubscriptions("")
	if len(report) != 2 {
		t.Fatalf("report keys = %d, want air+second", len(report))
	}
	airReport := report["air"].(map[string]any)
	if slots := airReport["slots"].([]string); strings.Join(slots, ",") != "air#1,air#2,air#3" {
		t.Fatalf("air slots = %v", slots)
	}
	if skipped := airReport["skipped"].([]string); strings.Join(skipped, ",") != "inline-ss,ss-node" {
		t.Fatalf("air skipped = %v", skipped)
	}
	if errorsList := airReport["errors"].([]string); len(errorsList) != 1 || errorsList[0] != "下载失败：HTTP 500" {
		t.Fatalf("air errors = %v", errorsList)
	}
	secondReport := report["second"].(map[string]any)
	if slots := secondReport["slots"].([]string); len(slots) != 1 || slots[0] != "second#1" {
		t.Fatalf("second slots = %v", slots)
	}
	if skipped := secondReport["skipped"].([]string); skipped == nil || len(skipped) != 0 {
		t.Fatalf("second skipped must be an empty non-nil list: %#v", secondReport["skipped"])
	}
	if errorsList := secondReport["errors"].([]string); errorsList == nil || len(errorsList) != 0 {
		t.Fatalf("second errors must be an empty non-nil list: %#v", secondReport["errors"])
	}
	if _, present := report["plain"]; present {
		t.Fatal("a slot without subscription lines must not be expanded")
	}
	if raw, _ := json.Marshal(secondReport); !strings.Contains(string(raw), `"skipped":[]`) || !strings.Contains(string(raw), `"errors":[]`) {
		t.Fatalf("empty report lists must marshal as []: %s", raw)
	}

	wantChildren := map[string]struct{ proxy, label, parent string }{
		"air#1":    {"socks5://10.0.0.3:1080", "inline-node", "air"},
		"air#2":    {"http://10.0.0.1:3128", "node-a", "air"},
		"air#3":    {"socks5://10.0.0.2:1080", "10.0.0.2:1080", "air"},
		"second#1": {"http://u:p@1.2.3.4:8080", "web", "second"},
	}
	for id, want := range wantChildren {
		child, ok := pool.Get(id)
		if !ok {
			t.Fatalf("child %s missing", id)
		}
		if child.Proxy != want.proxy || child.Label != want.label || child.Parent != want.parent || !child.Enabled || child.Origin != "runtime" {
			t.Errorf("child %s = %+v", id, child)
		}
	}
	if pool.Len() != 7 {
		t.Fatalf("pool size = %d, want 3 parents + 4 children", pool.Len())
	}
	ids := []string{}
	for _, spec := range pool.All() {
		ids = append(ids, spec.ID)
	}
	if strings.Join(ids, ",") != "air,second,plain,air#1,air#2,air#3,second#1" {
		t.Fatalf("registration order = %v", ids)
	}
	mu.Lock()
	if hits != 1 {
		t.Errorf("subscription fetched %d times, want 1", hits)
	}
	// The subscription shrinks to a single dialable node under a new name.
	served = "http://10.0.0.9:3128#new-node\nss://YWVzLTEyOC1nY206cGFzcw==@9.9.9.9:443#ss-node\n"
	mu.Unlock()

	// Operator overrides on a child: renamed and parked. A stale child that
	// the subscription no longer produces is added to prove pruning.
	firstChild, _ := pool.Get("air#1")
	firstChild.Label = "renamed"
	firstChild.Enabled = false
	if _, err := pool.Upsert(firstChild); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Upsert(egress.EgressSpec{ID: "air#9", Parent: "air", Proxy: "http://9.9.9.9:1", Enabled: true, Origin: "runtime"}); err != nil {
		t.Fatal(err)
	}

	reReport := pool.ExpandSubscriptions("air")
	if len(reReport) != 1 {
		t.Fatalf("only=air report keys = %d", len(reReport))
	}
	reAir := reReport["air"].(map[string]any)
	if slots := reAir["slots"].([]string); strings.Join(slots, ",") != "air#1,air#2" {
		t.Fatalf("re-expanded slots = %v", slots)
	}
	if skipped := reAir["skipped"].([]string); strings.Join(skipped, ",") != "inline-ss,ss-node" {
		t.Fatalf("re-expanded skipped = %v", skipped)
	}
	if _, stale := pool.Get("air#3"); stale {
		t.Fatal("a node the subscription shrank below must be pruned")
	}
	if _, stale := pool.Get("air#9"); stale {
		t.Fatal("a stale child of the container must be pruned")
	}
	kept, _ := pool.Get("air#1")
	if kept.Label != "renamed" || kept.Enabled || kept.Proxy != "socks5://10.0.0.3:1080" {
		t.Fatalf("per-node overrides lost: %+v", kept)
	}
	// air#2 keeps the label it had (legacy old.label wins over the new name)
	// while its address follows the subscription's new node.
	secondChild, _ := pool.Get("air#2")
	if secondChild.Label != "node-a" || secondChild.Proxy != "http://10.0.0.9:3128" || !secondChild.Enabled {
		t.Fatalf("air#2 = %+v", secondChild)
	}
	if other, ok := pool.Get("second#1"); !ok || other.Label != "web" {
		t.Fatalf("only=air must not touch other containers: %+v", other)
	}
	if pool.Len() != 6 {
		t.Fatalf("pool size after re-expansion = %d, want 6", pool.Len())
	}
	if unknown := pool.ExpandSubscriptions("nobody"); len(unknown) != 0 {
		t.Fatalf("unknown only = %v", unknown)
	}
}

// A container whose every line is undialable produces an empty slot list and
// registers no children; the skipped names still explain why.
func TestExpandSubscriptionsAllSkippedRegistersNothing(t *testing.T) {
	pool := egress.NewPool()
	container, err := egress.NewSpec("ssonly", "", "", egress.WithSubscription([]string{
		"ss://YWVzLTEyOC1nY206cGFzcw==@1.1.1.1:443#only-ss",
		"junk-without-scheme",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.AddSpec(container); err != nil {
		t.Fatal(err)
	}
	report := pool.ExpandSubscriptions("")
	section := report["ssonly"].(map[string]any)
	if slots := section["slots"].([]string); slots == nil || len(slots) != 0 {
		t.Fatalf("slots = %#v, want empty non-nil", section["slots"])
	}
	if skipped := section["skipped"].([]string); strings.Join(skipped, ",") != "only-ss" {
		t.Fatalf("skipped = %v", skipped)
	}
	if errorsList := section["errors"].([]string); len(errorsList) != 1 || errorsList[0] != "没有解析到任何代理节点" {
		t.Fatalf("errors = %v", errorsList)
	}
	if pool.Len() != 1 {
		t.Fatalf("pool size = %d, want only the container", pool.Len())
	}
}

// TestProbeReportsTheObservedAddressAndRefusals: Probe asks the echo URL
// through the resolved exit — direct, an inline or registered HTTP proxy, or
// a local source address — extracts the address from prose or JSON, measures
// latency, and reports resolution failures, HTTP errors and network errors
// with ok=false instead of raising.
func TestProbeReportsTheObservedAddressAndRefusals(t *testing.T) {
	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ip":
			_, _ = w.Write([]byte("当前 IP：203.0.113.7 来自于：中国 福建 漳州 电信"))
		case "/json":
			_, _ = w.Write([]byte(`{"ip":"198.51.100.9"}`))
		case "/fail":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/slow":
			time.Sleep(300 * time.Millisecond)
			_, _ = w.Write([]byte("203.0.113.7"))
		case "/moved":
			http.Redirect(w, r, "/ip", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer echo.Close()
	withProbeURL(t, echo.URL+"/ip")

	pool := egress.NewPool()
	result := pool.Probe("", "", 5)
	if result["ok"] != true || result["ip"] != "203.0.113.7" || result["egress_id"] != "direct" || result["error"] != "" {
		t.Fatalf("direct probe = %#v", result)
	}
	if latency, ok := result["latency_ms"].(int64); !ok || latency < 0 {
		t.Fatalf("latency_ms = %#v", result["latency_ms"])
	}
	if again := pool.Probe("direct", "", 5); again["ok"] != true || again["ip"] != "203.0.113.7" {
		t.Fatalf("named direct probe = %#v", again)
	}
	egress.ProbeURL = echo.URL + "/json"
	if json := pool.Probe("", "", 5); json["ok"] != true || json["ip"] != "198.51.100.9" {
		t.Fatalf("json probe = %#v", json)
	}
	// Redirects are not followed (legacy follow_redirects=False): the 302 is
	// the answer, status < 400 keeps ok=true, and ExtractIP falls back to the
	// first line of the redirect page — the legacy _extract_ip oracle returns
	// the very same literal for Go's http.Redirect body.
	egress.ProbeURL = echo.URL + "/moved"
	if moved := pool.Probe("", "", 5); moved["ok"] != true || moved["ip"] != `<a href="/ip">Found</a>.` || moved["egress_id"] != "direct" || moved["error"] != "" {
		t.Fatalf("redirect probe = %#v", moved)
	}
	egress.ProbeURL = echo.URL + "/ip"

	// Resolution refusals carry the legacy messages verbatim.
	unknown := pool.Probe("ghost", "", 5)
	if unknown["ok"] != false || unknown["egress_id"] != "ghost" || unknown["ip"] != "" ||
		unknown["error"] != `account declares egress_id "ghost" but no [[egress]] slot with that id is configured; refusing to fall back to direct` {
		t.Fatalf("unknown slot probe = %#v", unknown)
	}
	if _, ok := unknown["latency_ms"].(int64); !ok {
		t.Fatalf("failed probe still reports latency: %#v", unknown)
	}
	disabled, _ := egress.NewSpec("off", "http://127.0.0.1:3128", "", egress.WithEnabled(false))
	if err := pool.AddSpec(disabled); err != nil {
		t.Fatal(err)
	}
	if res := pool.Probe("off", "", 5); res["ok"] != false || res["egress_id"] != "off" || res["error"] != `egress slot "off" is disabled` {
		t.Fatalf("disabled slot probe = %#v", res)
	}
	container, _ := egress.NewSpec("air", "", "", egress.WithSubscription([]string{"socks5://10.0.0.3:1080#n"}))
	if err := pool.AddSpec(container); err != nil {
		t.Fatal(err)
	}
	if res := pool.Probe("air", "", 5); res["ok"] != false || res["egress_id"] != "air" ||
		res["error"] != `egress slot "air" is a subscription container; point the account at one of its exits (air#1 …) instead` {
		t.Fatalf("container probe = %#v", res)
	}

	// A registered HTTP proxy is actually used: the echo request arrives at
	// the proxy with the absolute target URL.
	var proxyMu sync.Mutex
	proxyHits := 0
	seenTarget := ""
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyMu.Lock()
		proxyHits++
		seenTarget = r.URL.String()
		proxyMu.Unlock()
		_, _ = w.Write([]byte("ip 192.0.2.55 from proxy"))
	}))
	defer proxy.Close()
	proxied, err := egress.NewSpec("px", proxy.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.AddSpec(proxied); err != nil {
		t.Fatal(err)
	}
	res := pool.Probe("px", "", 5)
	if res["ok"] != true || res["ip"] != "192.0.2.55" || res["egress_id"] != "px" {
		t.Fatalf("registered proxy probe = %#v", res)
	}
	inline := pool.Probe("", proxy.URL, 5)
	if inline["ok"] != true || inline["ip"] != "192.0.2.55" || inline["egress_id"] != "inline" {
		t.Fatalf("inline proxy probe = %#v", inline)
	}
	proxyMu.Lock()
	if proxyHits != 2 || !strings.HasPrefix(seenTarget, echo.URL+"/ip") {
		t.Errorf("proxy hits = %d target = %q", proxyHits, seenTarget)
	}
	proxyMu.Unlock()

	// A local source address is honoured by the dialer.
	local, err := egress.NewSpec("local-src", "", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.AddSpec(local); err != nil {
		t.Fatal(err)
	}
	if got := pool.Probe("local-src", "", 5); got["ok"] != true || got["egress_id"] != "local-src" || got["ip"] != "203.0.113.7" {
		t.Fatalf("local address probe = %#v", got)
	}

	// HTTP status >= 400 is a failed probe reading "HTTP <code>".
	egress.ProbeURL = echo.URL + "/fail"
	failed := pool.Probe("", "", 5)
	if failed["ok"] != false || failed["egress_id"] != "direct" || failed["error"] != "HTTP 503" || failed["ip"] != "" {
		t.Fatalf("http failure probe = %#v", failed)
	}
	// Timeouts and refused connections are failures, not panics.
	egress.ProbeURL = echo.URL + "/slow"
	started := time.Now()
	slow := pool.Probe("", "", 0.05)
	if slow["ok"] != false || slow["error"] == "" || slow["egress_id"] != "direct" {
		t.Fatalf("slow probe = %#v", slow)
	}
	if time.Since(started) > 3*time.Second {
		t.Fatal("probe timeout did not fire")
	}
	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closed.URL
	closed.Close()
	egress.ProbeURL = closedURL + "/ip"
	down := pool.Probe("", "", 5)
	if down["ok"] != false || down["error"] == "" || down["egress_id"] != "direct" || down["ip"] != "" {
		t.Fatalf("network failure probe = %#v", down)
	}
}
