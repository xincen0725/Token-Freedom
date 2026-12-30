package egress_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/egress"
)

func writeEgressConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadConfigSlotsReadsEgressTables(t *testing.T) {
	path := writeEgressConfig(t, `
[[providers]]
id = "grok-intl"
kind = "grok-native"
egress_id = "hk"

[[egress]]
id = "hk"
proxy = "http://user:pw@127.0.0.1:7890"
label = "Hong Kong"

[[egress]]
id = "off"
proxy = "socks5://127.0.0.1:1080"
enabled = false

[[egress]]
id = "local"
local_address = "10.0.0.2"

[[egress]]
id = "ctx"
subscription = ["https://sub.example/a", "https://sub.example/b"]
`)
	slots, err := egress.LoadConfigSlots(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(slots) != 4 {
		t.Fatalf("slots = %d", len(slots))
	}
	if slots[0].ID != "hk" || slots[0].Proxy != "http://user:pw@127.0.0.1:7890" || slots[0].Label != "Hong Kong" || !slots[0].Enabled || slots[0].Origin != "config" {
		t.Errorf("hk: %+v", slots[0])
	}
	if slots[1].ID != "off" || slots[1].Enabled {
		t.Errorf("off: %+v", slots[1])
	}
	if slots[2].LocalAddress != "10.0.0.2" || slots[2].Proxy != "" {
		t.Errorf("local: %+v", slots[2])
	}
	if len(slots[3].Subscription) != 2 {
		t.Errorf("subscription: %+v", slots[3])
	}
	// Registration order is preserved by All (the first-slot fallback).
	all := egress.NewPool()
	for _, slot := range slots {
		if err := all.AddSpec(slot); err != nil {
			t.Fatal(err)
		}
	}
	ordered := all.All()
	if len(ordered) != 4 || ordered[0].ID != "hk" || ordered[1].ID != "off" || ordered[2].ID != "local" || ordered[3].ID != "ctx" {
		t.Fatalf("All order: %+v", ordered)
	}
}

func TestLoadConfigSlotsMissingOrEmptyIsFine(t *testing.T) {
	slots, err := egress.LoadConfigSlots(filepath.Join(t.TempDir(), "absent.toml"))
	if err != nil || len(slots) != 0 {
		t.Fatalf("missing file: %v %v", slots, err)
	}
	slots, err = egress.LoadConfigSlots(writeEgressConfig(t, "port = 8890\n"))
	if err != nil || len(slots) != 0 {
		t.Fatalf("no egress table: %v %v", slots, err)
	}
}

func TestLoadConfigSlotsRejectsMalformedTables(t *testing.T) {
	bad := map[string]string{
		"duplicate":       "[[egress]]\nid='a'\nproxy='http://127.0.0.1:1'\n[[egress]]\nid='a'\nproxy='http://127.0.0.1:2'\n",
		"bad scheme":      "[[egress]]\nid='a'\nproxy='ftp://127.0.0.1:1'\n",
		"direct reserved": "[[egress]]\nid='direct'\nproxy='http://127.0.0.1:1'\n",
		"both addresses":  "[[egress]]\nid='a'\nproxy='http://127.0.0.1:1'\nlocal_address='10.0.0.1'\n",
		"bad local":       "[[egress]]\nid='a'\nlocal_address='not-an-ip'\n",
		"no id":           "[[egress]]\nproxy='http://127.0.0.1:1'\n",
		"bad sub":         "[[egress]]\nid='a'\nsubscription=42\n",
	}
	for name, body := range bad {
		if _, err := egress.LoadConfigSlots(writeEgressConfig(t, body)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestBuildPoolConfigFirstThenRuntimeSlotsUpserted(t *testing.T) {
	dir := t.TempDir()
	configPath := writeEgressConfig(t, `
[[egress]]
id = "cfg"
proxy = "http://127.0.0.1:7890"

[[egress]]
id = "shared"
proxy = "http://127.0.0.1:7891"
`)
	runtimePath := filepath.Join(dir, "egress_slots.json")
	store := egress.NewSlotStore(runtimePath)
	runtimeSpec, err := egress.NewSpec("rt", "socks5://127.0.0.1:1080", "", egress.WithOrigin("runtime"))
	if err != nil {
		t.Fatal(err)
	}
	rotated, err := egress.NewSpec("cfg", "http://127.0.0.1:9999", "", egress.WithOrigin("runtime"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save([]egress.EgressSpec{runtimeSpec, rotated}); err != nil {
		t.Fatal(err)
	}
	pool, warnings, err := egress.BuildPool(configPath, runtimePath)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if len(warnings) != 1 {
		t.Fatalf("warnings = %v", warnings)
	}
	all := pool.All()
	if len(all) != 3 || all[0].ID != "cfg" || all[1].ID != "shared" || all[2].ID != "rt" {
		t.Fatalf("pool rows: %+v", all)
	}
	if spec, ok := pool.Get("cfg"); !ok || spec.Proxy != "http://127.0.0.1:7890" || spec.Origin != "config" {
		t.Fatalf("config slot must survive the runtime upsert: %+v", spec)
	}
	if spec, ok := pool.Get("rt"); !ok || spec.Proxy != "socks5://127.0.0.1:1080" {
		t.Fatalf("runtime slot: %+v", spec)
	}
	// No runtime file: config slots alone.
	pool, warnings, err = egress.BuildPool(configPath, filepath.Join(dir, "absent.json"))
	if err != nil || len(warnings) != 0 || len(pool.All()) != 2 {
		t.Fatalf("config only: %v %v %d", err, warnings, len(pool.All()))
	}
}
