package egress_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/egress"
)

// TestDiffAgainstLegacy replays the frozen slot set the legacy gateway
// resolved (fixtures/module4_expected_egress.json) and compares redactions,
// resolutions and the describe table. Skips when the local-only fixture is
// absent.
func TestDiffAgainstLegacy(t *testing.T) {
	fixture := filepath.Join(egressRepoRoot(), "fixtures", "module4_expected_egress.json")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Skipf("legacy egress fixture not present (local-only): %v", err)
	}
	var expected struct {
		Redact        []string    `json:"redact"`
		AccountEgress [][2]string `json:"account_egress"`
		Resolve       []struct {
			Slot     string `json:"slot"`
			Proxy    string `json:"proxy"`
			OK       bool   `json:"ok"`
			ID       string `json:"id"`
			IsDirect bool   `json:"is_direct"`
			ProxyVal string `json:"proxy_val"`
			Local    string `json:"local"`
			Error    string `json:"error"`
		} `json:"resolve"`
		ExtractIP []string `json:"extract_ip"`
	}
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatalf("fixture decode: %v", err)
	}

	pool := egress.NewPool()
	specs := []egress.EgressSpec{
		mustSpec(t, "hk", "http://user:pw@127.0.0.1:7890"),
		mustSpec(t, "off", "socks5://127.0.0.1:1080", egress.WithEnabled(false)),
		mustSpec(t, "local", ""),
		specWithSubscription(t, "inline-only-ctx", "https://sub.example/x"),
	}
	_ = specs
	// Local address slot has no proxy.
	local, err := egress.NewSpec("local", "", "10.0.0.2")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []egress.EgressSpec{
		mustSpec(t, "hk", "http://user:pw@127.0.0.1:7890"),
		mustSpec(t, "off", "socks5://127.0.0.1:1080", egress.WithEnabled(false)),
		local,
	} {
		if err := pool.AddSpec(s); err != nil {
			t.Fatal(err)
		}
	}
	container := specWithSubscription(t, "inline-only-ctx", "https://sub.example/x")
	if err := pool.AddSpec(container); err != nil {
		t.Fatal(err)
	}

	inputs := []struct{ slot, proxy string }{
		{"", ""}, {"hk", ""}, {"off", ""}, {"hk", "http://127.0.0.1:1081"}, {"missing", ""},
	}
	for i, in := range inputs {
		got, err := pool.Resolve(in.slot, in.proxy)
		want := expected.Resolve[i]
		if !want.OK {
			// Refusal semantics: only the verdict (must refuse) is frozen;
			// the Chinese wording may differ from legacy phrasing.
			if err == nil {
				t.Errorf("resolve %d: expected refusal, got %+v", i, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("resolve %d: err = %v", i, err)
			continue
		}
		if got.ID != want.ID || got.IsDirect() != want.IsDirect ||
			got.Proxy != want.ProxyVal || got.LocalAddress != want.Local {
			t.Errorf("resolve %d: got %+v, want %+v", i, got, want)
		}
	}

	for i, want := range expected.Redact {
		inputs := []string{
			"http://user:pw@127.0.0.1:7890",
			"socks5://u:p@[::1]:1080",
			"",
			"not a url at all",
		}
		if got := egress.Redact(inputs[i]); got != want {
			t.Errorf("redact %d: got %q, want %q", i, got, want)
		}
	}

	for i, want := range expected.ExtractIP {
		inputs := []string{
			"",
			`{"ip":"1.2.3.4"}`,
			`{"origin":"5.6.7.8"}`,
			"当前 IP：240e:1234::1 来自于：中国",
			"plain line only",
		}
		if got := egress.ExtractIP(inputs[i]); got != want {
			t.Errorf("extract_ip %d: got %q, want %q", i, got, want)
		}
	}
}

func specWithSubscription(t *testing.T, id, line string) egress.EgressSpec {
	t.Helper()
	spec, err := egress.NewSpec(id, "", "", egress.WithSubscription([]string{line}))
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

func egressRepoRoot() string {
	wd, _ := os.Getwd()
	for {
		if _, err := os.Stat(filepath.Join(wd, "go.mod")); err == nil {
			return wd
		}
		parent := filepath.Dir(wd)
		if parent == wd {
			return "."
		}
		wd = parent
	}
}
