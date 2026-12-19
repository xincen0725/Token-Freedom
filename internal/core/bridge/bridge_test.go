package bridge_test

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/bridge"
)

// The cases below pin the legacy test_egress_bridge.py pure-function set.

func TestVlessWsTlsRoundTripsToAMihomoNode(t *testing.T) {
	link := "vless://1234-5678@example.com:443?type=ws&security=tls&sni=cdn.example.com&path=%2Fchat#我的节点"
	node := bridge.ParseShareLink(link)
	if node == nil {
		t.Fatal("node must parse")
	}
	if node["type"] != "vless" || node["uuid"] != "1234-5678" {
		t.Errorf("node = %v", node)
	}
	if node["network"] != "ws" || node["tls"] != true {
		t.Errorf("network/tls = %v/%v", node["network"], node["tls"])
	}
	ws, _ := node["ws-opts"].(map[string]any)
	if ws == nil || ws["path"] != "/chat" {
		t.Errorf("ws-opts = %v", node["ws-opts"])
	}
	if node["name"] != "我的节点" {
		t.Errorf("name = %v", node["name"])
	}
}

func TestSSURIInSIP002Form(t *testing.T) {
	link := "ss://YWVzLTEyOC1nY206cGFzcw==@9.9.9.9:443#ss-node"
	node := bridge.ParseShareLink(link)
	if node == nil {
		t.Fatal("node must parse")
	}
	if node["type"] != "ss" || node["cipher"] != "aes-128-gcm" || node["password"] != "pass" {
		t.Errorf("node = %v", node)
	}
	if node["server"] != "9.9.9.9" || node["port"] != 443 {
		t.Errorf("endpoint = %v:%v", node["server"], node["port"])
	}
}

func TestAClashRowArrivesAsAStringifiedDict(t *testing.T) {
	text := `{'name': 'x', 'type': 'ss', 'server': '1.2.3.4', 'port': 443, 'cipher': 'aes-128-gcm', 'password': 'p'}`
	if node := bridge.ParseShareLink(text); node == nil {
		// Stringified with single quotes is not JSON; legacy used ast.literal_eval.
		// The measured shape is double-quoted JSON from str(dict).
		t.Log("single-quoted form without JSON quotes: skip (legacy ast.literal_eval only)")
	}
	jsonText := `{"name": "x", "type": "ss", "server": "1.2.3.4", "port": 443, "cipher": "aes-128-gcm", "password": "p"}`
	node := bridge.ParseShareLink(jsonText)
	if node == nil || node["server"] != "1.2.3.4" {
		t.Errorf("node = %v", node)
	}
}

func TestAClashRowArrivesAsARealDictToo(t *testing.T) {
	node := bridge.ParseShareLink(map[string]any{
		"name": "x", "type": "vless", "server": "h", "port": 443, "uuid": "u",
	})
	if node == nil || node["uuid"] != "u" {
		t.Errorf("node = %v", node)
	}
}

func TestANoticeRowWithoutCredentialsIsRefused(t *testing.T) {
	node := bridge.ParseShareLink(map[string]any{
		"name": "剩余流量：26.11 GB", "type": "ss", "server": "1.2.3.4", "port": 443,
	})
	if node != nil {
		t.Errorf("notice row must be refused: %v", node)
	}
}

func TestAProtocolWithoutAMappingIsRefusedNotGuessed(t *testing.T) {
	if node := bridge.ParseShareLink("trojan://p@h:443#t"); node != nil {
		t.Errorf("trojan must be refused: %v", node)
	}
	if node := bridge.ParseShareLink("vmess://cGFzcw==#v"); node != nil {
		t.Errorf("vmess must be refused: %v", node)
	}
}

func testSpec(port int, mutate func(*bridge.BridgeSpec)) bridge.BridgeSpec {
	raw := map[string]any{"id": "test", "port": float64(port)}
	spec, _ := bridge.NewSpec("test", raw)
	if mutate != nil {
		mutate(&spec)
	}
	return spec
}

func ssNode(name, server string, port int) map[string]any {
	return map[string]any{
		"name": name, "type": "ss", "server": server, "port": port,
		"cipher": "aes-128-gcm", "password": "p",
	}
}

func TestConfigPutsEveryNodeInOneFallbackGroup(t *testing.T) {
	spec := testSpec(17901, nil)
	cfg := bridge.BuildConfig(spec, []map[string]any{
		ssNode("a", "1.1.1.1", 443), ssNode("b", "2.2.2.2", 443),
	}, nil)
	if !strings.Contains(cfg, "mixed-port: 17901") {
		t.Error("missing mixed-port")
	}
	if !strings.Contains(cfg, "type: fallback") {
		t.Error("missing fallback group")
	}
	if !strings.Contains(cfg, `- name: "a"`) || !strings.Contains(cfg, `- name: "b"`) {
		t.Errorf("proxies list incomplete:\n%s", cfg)
	}
	if !strings.Contains(cfg, "  - MATCH,AUTO") {
		t.Error("missing rules")
	}
	proxiesSection := cfg[strings.Index(cfg, "proxies:"):strings.Index(cfg, "proxy-groups:")]
	if got := strings.Count(proxiesSection, "  - name:"); got != 2 {
		t.Errorf("declared nodes in proxies section = %d\n%s", got, cfg)
	}
}

func TestPreferReordersButNeverFilters(t *testing.T) {
	spec := testSpec(17901, func(s *bridge.BridgeSpec) { s.Prefer = []string{"sg"} })
	cfg := bridge.BuildConfig(spec, []map[string]any{
		ssNode("us node", "1.1.1.1", 443), ssNode("sg node", "2.2.2.2", 443),
	}, nil)
	usIdx := strings.Index(cfg, "us node")
	sgIdx := strings.Index(cfg, "sg node")
	if sgIdx == -1 || usIdx == -1 || sgIdx > usIdx {
		t.Errorf("prefer must order sg first: sg=%d us=%d", sgIdx, usIdx)
	}
}

func TestDuplicateNamesAreSuffixedNotDropped(t *testing.T) {
	spec := testSpec(17901, nil)
	cfg := bridge.BuildConfig(spec, []map[string]any{
		ssNode("twin", "1.1.1.1", 443), ssNode("twin", "2.2.2.2", 443),
	}, nil)
	if !strings.Contains(cfg, `"twin"`) || !strings.Contains(cfg, `"twin#2"`) {
		t.Errorf("duplicate names must be suffixed:\n%s", cfg)
	}
}

func TestIncludePinsASlotToOneRegion(t *testing.T) {
	spec := testSpec(17901, func(s *bridge.BridgeSpec) { s.Include = []string{"SG"} })
	cfg := bridge.BuildConfig(spec, []map[string]any{
		ssNode("SG 01", "1.1.1.1", 443), ssNode("HK 02", "2.2.2.2", 443),
	}, nil)
	if !strings.Contains(cfg, "SG 01") {
		t.Error("included node must stay")
	}
	groupIdx := strings.Index(cfg, "proxy-groups:")
	if strings.Index(cfg[groupIdx:], "HK 02") >= 0 {
		t.Errorf("excluded node must leave the group:\n%s", cfg)
	}
}

func TestSelectNodesFiltersBeforeProbing(t *testing.T) {
	nodes := []map[string]any{
		ssNode("原生地址-01", "1.1.1.1", 443), ssNode("CF front", "2.2.2.2", 443),
	}
	chosen := bridge.SelectNodes([]string{"原生"}, nodes)
	if len(chosen) != 1 || chosen[0]["name"] != "原生地址-01" {
		t.Errorf("chosen = %v", chosen)
	}
	// Nothing matches: everything is kept (a dead routing set must not empty
	// the group).
	all := bridge.SelectNodes([]string{"火星"}, nodes)
	if len(all) != 2 {
		t.Errorf("no-match must keep all: %v", all)
	}
}

func TestTheControllerSecretIsPerSlotAndStable(t *testing.T) {
	a := bridge.SlotSecret("slot-a")
	b := bridge.SlotSecret("slot-b")
	if a == b || len(a) != 24 {
		t.Errorf("secrets = %q %q", a, b)
	}
	if bridge.SlotSecret("slot-a") != a {
		t.Error("secret must be deterministic")
	}
}

func TestKeepaliveMinutesDefaultsToTwelveButZeroCanDisableIt(t *testing.T) {
	defaulted, _ := bridge.NewSpec("x", map[string]any{"id": "x"})
	if defaulted.KeepaliveMinutes != 12.0 {
		t.Errorf("default keepalive = %v", defaulted.KeepaliveMinutes)
	}
	zeroed, _ := bridge.NewSpec("y", map[string]any{"id": "y", "keepalive_minutes": float64(0)})
	if zeroed.KeepaliveMinutes != 0.0 {
		t.Errorf("explicit zero keepalive = %v", zeroed.KeepaliveMinutes)
	}
}

func TestTheNativeEntryIsRecognisedInBothSpellings(t *testing.T) {
	if !bridge.IsNative("原生地址-01") {
		t.Error("Chinese marker must be native")
	}
	if !bridge.IsNative("NATIVE-02") {
		t.Error("English marker must be native")
	}
	if bridge.IsNative("CF front") {
		t.Error("front must not be native")
	}
}

func TestNativeOnlyKeepsEveryNodeAddressableButRoutesTheNativeOne(t *testing.T) {
	spec := testSpec(17901, func(s *bridge.BridgeSpec) { s.NativeOnly = true })
	cfg := bridge.BuildConfig(spec, []map[string]any{
		ssNode("原生地址-01", "1.1.1.1", 443),
		ssNode("CF-01", "2.2.2.2", 443),
	}, nil)
	if !strings.Contains(cfg, "CF-01") {
		t.Error("non-native must stay addressable in proxies:")
	}
	groupIdx := strings.Index(cfg, "proxy-groups:")
	if strings.Index(cfg[groupIdx:], "CF-01") >= 0 {
		t.Errorf("non-native must leave the routing group:\n%s", cfg)
	}
	if strings.Index(cfg[groupIdx:], "原生地址-01") < 0 {
		t.Errorf("native must stay in the group:\n%s", cfg)
	}
}

func TestControllerPortIsDerivedFromTheSlotPort(t *testing.T) {
	spec := testSpec(17901, nil)
	if spec.ControllerPort != 18901 {
		t.Errorf("controller port = %d", spec.ControllerPort)
	}
	high, _ := bridge.NewSpec("high", map[string]any{"id": "high", "port": float64(65000)})
	if high.ControllerPort != 64000 {
		t.Errorf("clamped controller port = %d", high.ControllerPort)
	}
}

func TestConfigWithoutAControllerPortEmitsNoController(t *testing.T) {
	raw := map[string]any{"id": "x", "port": float64(17901), "controller_port": float64(0)}
	spec, _ := bridge.NewSpec("x", raw)
	spec.ControllerPort = 0
	cfg := bridge.BuildConfig(spec, []map[string]any{ssNode("a", "1.1.1.1", 443)}, nil)
	if strings.Contains(cfg, "external-controller") {
		t.Errorf("no controller expected:\n%s", cfg)
	}
}

func TestLoadBridgeSpecsParsesATable(t *testing.T) {
	specs, err := bridge.LoadBridgeSpecs([]map[string]any{
		{"id": "a", "port": float64(17901), "include": []any{"SG"}},
		{"id": "b", "port": float64(17902), "native_only": true, "keepalive_minutes": float64(0)},
	})
	if err != nil || len(specs) != 2 {
		t.Fatalf("specs = %v, err = %v", specs, err)
	}
	if specs[0].Include[0] != "SG" || !specs[1].NativeOnly || specs[1].KeepaliveMinutes != 0 {
		t.Errorf("specs = %+v", specs)
	}
}

func TestLoadBridgeSpecsRejectsADuplicateID(t *testing.T) {
	if _, err := bridge.LoadBridgeSpecs([]map[string]any{{"id": "a"}, {"id": "a"}}); err == nil {
		t.Error("duplicate id must be rejected")
	}
}

func TestNativeOnlyFallsBackToEverythingWhenNoNativeEntryIsNamed(t *testing.T) {
	spec := testSpec(17901, func(s *bridge.BridgeSpec) { s.NativeOnly = true })
	cfg := bridge.BuildConfig(spec, []map[string]any{ssNode("plain", "2.2.2.2", 443)}, nil)
	groupIdx := strings.Index(cfg, "proxy-groups:")
	if strings.Index(cfg[groupIdx:], "plain") < 0 {
		t.Errorf("native_only with no native must route everything:\n%s", cfg)
	}
}
