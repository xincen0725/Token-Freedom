// Package bridge ports the legacy providers/egress_bridge.py (P2 module #5,
// part 2): a subscription whose nodes need a local converter becomes one
// stable socks5 exit backed by an external core (mihomo). The pure functions
// (share-link parsing, node naming/filtering, config rendering, spec loading,
// keep-alive round bookkeeping) live here; process spawning, port reclaim and
// the network loops are injected through interfaces so the core stays
// testable without an OS probe.
package bridge

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Bridgeable schemes: the ones a plain http client cannot dial, i.e. the
// ones worth a bridge.
var bridgeable = map[string]bool{
	"ss": true, "ssr": true, "vmess": true, "vless": true,
	"trojan": true, "hysteria": true, "hysteria2": true,
}

const (
	TestIntervalSecs = 300
	ProbeTimeoutMS   = 5000
	ProbeURL         = "http://www.gstatic.com/generate_204"
	KeepaliveMinutes = 12.0
	FailedRetrySecs  = 300.0
)

var nativeMarkers = []string{"原生", "NATIVE"}

// IsNative reports whether the name is the non-Cloudflare entry of its
// subscription (two spellings because two panels are in use).
func IsNative(name string) bool {
	upper := strings.ToUpper(name)
	for _, marker := range nativeMarkers {
		if strings.Contains(upper, strings.ToUpper(marker)) {
			return true
		}
	}
	return false
}

// MatchesInclude answers whether name matches any include substring; empty
// include means no filter.
func MatchesInclude(name string, include []string) bool {
	if len(include) == 0 {
		return true
	}
	for _, want := range include {
		if want != "" && strings.Contains(name, want) {
			return true
		}
	}
	return false
}

// SelectNodes applies include. Keeps every node when nothing matches.
func SelectNodes(include []string, nodes []map[string]any) []map[string]any {
	if len(include) == 0 {
		return nodes
	}
	chosen := []map[string]any{}
	for _, node := range nodes {
		if MatchesInclude(asStr(node["name"]), include) {
			chosen = append(chosen, node)
		}
	}
	if len(chosen) == 0 {
		return nodes
	}
	return chosen
}

// BridgeSpec is one converter-backed exit slot, as declared in config.
type BridgeSpec struct {
	ID               string
	URL              string
	Subscription     []string
	Binary           string
	Port             int
	Label            string
	Enabled          bool
	Prefer           []string
	Include          []string
	RefreshHours     float64
	KeepaliveMinutes float64
	NativeOnly       bool
	ControllerPort   int
}

// NewSpec derives the controller port the way legacy __post_init__ does:
// port+1000, clamping to stay inside the 16-bit range.
func NewSpec(id string, raw map[string]any) (BridgeSpec, error) {
	spec := BridgeSpec{
		ID:               id,
		URL:              asStr(raw["url"]),
		Binary:           asStr(raw["binary"]),
		Label:            asStr(raw["label"]),
		Enabled:          true,
		KeepaliveMinutes: KeepaliveMinutes,
	}
	if raw["enabled"] != nil {
		spec.Enabled, _ = raw["enabled"].(bool)
	}
	spec.Subscription = stringList(raw["subscription"])
	spec.Prefer = stringList(raw["prefer"])
	spec.Include = stringList(raw["include"])
	spec.Port = asInt(raw["port"])
	spec.ControllerPort = asInt(raw["controller_port"])
	if raw["refresh_hours"] != nil {
		spec.RefreshHours = asFloat(raw["refresh_hours"])
	}
	if raw["keepalive_minutes"] != nil {
		spec.KeepaliveMinutes = asFloat(raw["keepalive_minutes"])
	}
	spec.NativeOnly, _ = raw["native_only"].(bool)
	if spec.ControllerPort == 0 && spec.Port != 0 {
		candidate := spec.Port + 1000
		if candidate > 65535 {
			candidate = spec.Port - 1000
		}
		spec.ControllerPort = candidate
	}
	return spec, nil
}

// LoadBridgeSpecs reads [[egress_bridge]] tables.
func LoadBridgeSpecs(raw []map[string]any) ([]BridgeSpec, error) {
	out := []BridgeSpec{}
	seen := map[string]bool{}
	for index, item := range raw {
		slot := strings.TrimSpace(asStr(item["id"]))
		if slot == "" {
			return nil, fmt.Errorf("egress_bridge[%d].id is required", index)
		}
		if seen[slot] {
			return nil, fmt.Errorf("egress_bridge[%d] duplicates id %q", index, slot)
		}
		seen[slot] = true
		spec, err := NewSpec(slot, item)
		if err != nil {
			return nil, err
		}
		out = append(out, spec)
	}
	return out, nil
}

func stringList(v any) []string {
	var out []string
	switch t := v.(type) {
	case []any:
		for _, line := range t {
			if text := strings.TrimSpace(asStr(line)); text != "" {
				out = append(out, text)
			}
		}
	case string:
		if text := strings.TrimSpace(t); text != "" {
			out = append(out, text)
		}
	}
	return out
}

func asStr(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int:
		return strconv.Itoa(t)
	case json.Number:
		return t.String()
	default:
		return ""
	}
}

func asInt(v any) int {
	switch t := v.(type) {
	case int:
		return t
	case float64:
		return int(t)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(t))
		return n
	default:
		return 0
	}
}

func asFloat(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case int:
		return float64(t)
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(t), 64)
		return f
	default:
		return 0
	}
}

// Clash passthrough fields: only these are copied so a panel's non-proxy rows
// cannot leak into the generated config.
var clashPassthrough = map[string]bool{
	"name": true, "type": true, "server": true, "port": true, "uuid": true,
	"password": true, "cipher": true, "network": true, "tls": true,
	"servername": true, "client-fingerprint": true, "udp": true,
	"skip-cert-verify": true, "alpn": true, "flow": true, "plugin": true,
	"plugin-opts": true, "ws-opts": true, "grpc-opts": true, "h2-opts": true,
	"http-opts": true, "reality-opts": true, "obfs": true, "obfs-param": true,
	"protocol": true, "protocol-param": true, "up": true, "down": true,
}

// ParseShareLink converts one node to a mihomo proxy dict, or nil when
// unsupported. Accepts a share URI (vless://, ss://), a dict, and a
// stringified Clash dict (the shape subscription.parse_text reports).
func ParseShareLink(link any) map[string]any {
	if dict, ok := link.(map[string]any); ok {
		return fromClashDict(dict)
	}
	if text, ok := link.(string); ok && strings.HasPrefix(strings.TrimSpace(text), "{") {
		var parsed map[string]any
		if err := json.Unmarshal([]byte(text), &parsed); err != nil {
			return nil
		}
		return fromClashDict(parsed)
	}
	text, ok := link.(string)
	if !ok {
		return nil
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	parsed, err := parseURI(text)
	if err != nil {
		return nil
	}
	scheme := strings.ToLower(parsed.Scheme())
	if !bridgeable[scheme] {
		return nil
	}
	query := parsed.u.Query()
	rawFragment := parsed.u.Fragment
	if unescaped, err := unescape(rawFragment); err == nil {
		rawFragment = unescaped
	}
	name := rawFragment
	if name == "" {
		name = scheme + "-" + parsed.Hostname()
	}
	one := func(key, fallback string) string {
		if values, ok := query[key]; ok && len(values) > 0 {
			return values[0]
		}
		return fallback
	}
	if scheme == "ss" {
		return parseSSURI(parsed, one, name)
	}
	if scheme != "vless" {
		return nil
	}
	network := one("type", "tcp")
	tlsFlag := one("security", "") == "tls"
	username := ""
	if parsed.User() != nil {
		username = parsed.User().Username()
	}
	node := map[string]any{
		"name": name, "type": "vless", "server": parsed.Hostname(),
		"port": parsedPort(parsed.Port()), "uuid": username,
		"network": network, "tls": tlsFlag, "udp": true,
	}
	if node["server"] == "" || node["uuid"] == "" {
		return nil
	}
	if tlsFlag {
		node["servername"] = firstNonEmpty(one("sni", ""), asStr(node["server"]))
		node["client-fingerprint"] = one("fp", "chrome")
		if one("alpn", "") != "" {
			parts := []string{}
			for _, a := range strings.Split(one("alpn", ""), ",") {
				if a != "" {
					parts = append(parts, a)
				}
			}
			node["alpn"] = parts
		}
		node["skip-cert-verify"] = one("allowInsecure", "0") == "1" || one("allowInsecure", "0") == "true"
	}
	switch network {
	case "ws":
		node["ws-opts"] = map[string]any{
			"path":    one("path", "/"),
			"headers": map[string]any{"Host": firstNonEmpty(one("host", ""), asStr(node["server"]))},
		}
	case "grpc":
		node["grpc-opts"] = map[string]any{"grpc-service-name": one("serviceName", "")}
	case "tcp":
		if one("headerType", "") == "http" {
			node["http-opts"] = map[string]any{"path": []any{one("path", "/")}}
		}
	}
	return node
}

// fromClashDict converts a Clash proxies row to the re-emittable subset.
// Notice rows (real type, missing the protocol's required fields) are
// refused.
func fromClashDict(raw map[string]any) map[string]any {
	kind := strings.ToLower(asStr(raw["type"]))
	if !bridgeable[kind] {
		return nil
	}
	node := map[string]any{}
	for key, value := range raw {
		if clashPassthrough[key] {
			node[key] = value
		}
	}
	node["type"] = kind
	node["name"] = asStr(raw["name"])
	if node["name"] == "" {
		node["name"] = kind + "-" + asStr(raw["server"])
	}
	if asStr(node["server"]) == "" || asInt(node["port"]) == 0 {
		return nil
	}
	if kind == "ss" && (asStr(node["cipher"]) == "" || asStr(node["password"]) == "") {
		return nil
	}
	if (kind == "vless" || kind == "vmess") && asStr(node["uuid"]) == "" {
		return nil
	}
	if (kind == "trojan" || kind == "hysteria" || kind == "hysteria2") && asStr(node["password"]) == "" {
		return nil
	}
	return node
}

// parseSSURI handles the two ss:// encodings (SIP002 and legacy
// whole-body base64).
func parseSSURI(parsed *uri, one func(string, string) string, name string) map[string]any {
	method := ""
	password := ""
	if parsed.User() != nil && parsed.User().Username() != "" && parsed.Hostname() != "" {
		if parsed.User() == nil {
			return nil
		}
		decoded := decodeB64(parsed.User().Username())
		if strings.Contains(decoded, ":") {
			method, password, _ = strings.Cut(decoded, ":")
		} else {
			method = parsed.User().Username()
			password, _ = parsed.User().Password()
		}
	} else {
		body := parsed.Host()
		if body == "" {
			body = strings.TrimPrefix(parsed.Path(), "/")
		}
		decoded := decodeB64(body)
		if !strings.Contains(decoded, "@") {
			return nil
		}
		creds, hostport, _ := strings.Cut(decoded, "@") // rpartition semantics
		// rpartition: last @
		lastAt := strings.LastIndex(decoded, "@")
		if lastAt >= 0 {
			creds = decoded[:lastAt]
			hostport = decoded[lastAt+1:]
		}
		_ = creds
		method, password, _ = strings.Cut(decoded[:lastAt], ":")
		host, port, _ := strings.Cut(hostport, ":")
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
		if host == "" {
			return nil
		}
		portNum := 443
		if n, err := strconv.Atoi(port); err == nil {
			portNum = n
		}
		return map[string]any{
			"name": name, "type": "ss", "server": host, "port": portNum,
			"cipher": method, "password": password, "udp": true,
		}
	}
	if method == "" || password == "" || parsed.Hostname() == "" {
		return nil
	}
	node := map[string]any{
		"name": name, "type": "ss", "server": parsed.Hostname(),
		"port": parsedPort(parsed.Port()), "cipher": method, "password": password, "udp": true,
	}
	if one("plugin", "") != "" {
		node["plugin"] = one("plugin", "")
	}
	return node
}

func parsedPort(port string) int {
	if port == "" {
		return 443
	}
	n, err := strconv.Atoi(port)
	if err != nil || n <= 0 {
		return 443
	}
	return n
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// NameNodes gives every node a unique name, in place.
func NameNodes(nodes []map[string]any) []map[string]any {
	used := map[string]int{}
	for _, node := range nodes {
		name := asStr(node["name"])
		if name == "" {
			name = "node"
		}
		if used[name] > 0 {
			used[name]++
			node["name"] = fmt.Sprintf("%s#%d", name, used[name])
		} else {
			used[name] = 1
			node["name"] = name
		}
	}
	return nodes
}

// SlotSecret is the per-slot controller secret, deterministic so a restart
// does not invalidate an in-flight probe.
func SlotSecret(slotID string) string {
	sum := sha256.Sum256([]byte("apihub-egress-bridge:" + slotID))
	return hex.EncodeToString(sum[:])[:24]
}

// BuildConfig renders a mihomo config exposing spec.Port backed by a
// fallback group over every node. active selects the routed subset (nil =
// all). secret, when supplied, is written as the controller auth line —
// legacy wrote it only when the caller supplied one, so it is variadic here.
func BuildConfig(spec BridgeSpec, nodes []map[string]any, active []string, secretArg ...string) string {
	secret := ""
	if len(secretArg) > 0 {
		secret = secretArg[0]
	}
	ordered := NameNodes(copyNodes(nodes))
	if len(spec.Prefer) > 0 {
		rank := func(node map[string]any) int {
			name := asStr(node["name"])
			for index, want := range spec.Prefer {
				if want != "" && strings.Contains(name, want) {
					return index
				}
			}
			return len(spec.Prefer)
		}
		sortNodes(ordered, func(a, b map[string]any) bool { return rank(a) < rank(b) })
	}
	routing := ordered
	if len(spec.Include) > 0 {
		included := []map[string]any{}
		for _, node := range ordered {
			if MatchesInclude(asStr(node["name"]), spec.Include) {
				included = append(included, node)
			}
		}
		if len(included) > 0 {
			routing = included
		}
	}
	if spec.NativeOnly {
		natives := []map[string]any{}
		for _, node := range routing {
			if IsNative(asStr(node["name"])) {
				natives = append(natives, node)
			}
		}
		if len(natives) > 0 {
			routing = natives
		}
	}
	if active != nil {
		wanted := map[string]bool{}
		for _, name := range active {
			wanted[name] = true
		}
		filtered := []map[string]any{}
		for _, node := range routing {
			if wanted[asStr(node["name"])] {
				filtered = append(filtered, node)
			}
		}
		if len(filtered) > 0 {
			routing = filtered
		}
	}

	lines := []string{
		"# Generated by apihub.  Do not edit: it is rewritten on every start.",
		fmt.Sprintf("mixed-port: %d", spec.Port),
	}
	if spec.ControllerPort != 0 {
		lines = append(lines, fmt.Sprintf("external-controller: 127.0.0.1:%d", spec.ControllerPort))
		if secret != "" {
			lines = append(lines, "secret: "+yamlStr(secret))
		}
	}
	lines = append(lines, "allow-lan: false", "mode: rule", "log-level: warning", "ipv6: false", "proxies:")
	for _, node := range ordered {
		lines = append(lines, "  - name: "+yamlStr(asStr(node["name"])))
		singleKeys := []string{"type", "server", "port", "uuid", "password", "cipher", "network", "servername", "flow", "plugin"}
		for _, key := range singleKeys {
			if value, ok := node[key]; ok && value != nil && value != "" {
				if n, ok := value.(int); ok {
					lines = append(lines, fmt.Sprintf("    %s: %d", key, n))
				} else if f, ok := value.(float64); ok {
					lines = append(lines, fmt.Sprintf("    %s: %v", key, f))
				} else {
					lines = append(lines, fmt.Sprintf("    %s: %s", key, yamlStr(asStr(value))))
				}
			}
		}
		if tls, ok := node["tls"].(bool); ok {
			if tls {
				lines = append(lines, "    tls: true")
			} else {
				lines = append(lines, "    tls: false")
			}
		}
		if fp := asStr(node["client-fingerprint"]); fp != "" {
			lines = append(lines, "    client-fingerprint: "+fp)
		}
		if alpn, ok := node["alpn"].([]string); ok && len(alpn) > 0 {
			quoted := make([]string, 0, len(alpn))
			for _, a := range alpn {
				quoted = append(quoted, yamlStr(a))
			}
			lines = append(lines, "    alpn: ["+strings.Join(quoted, ", ")+"]")
		}
		if truthyNode(node["skip-cert-verify"]) {
			lines = append(lines, "    skip-cert-verify: true")
		}
		if truthyNode(node["udp"]) {
			lines = append(lines, "    udp: true")
		}
		for _, opt := range []string{"ws-opts", "grpc-opts", "h2-opts", "http-opts", "reality-opts", "plugin-opts"} {
			body, ok := node[opt].(map[string]any)
			if !ok || len(body) == 0 {
				continue
			}
			lines = append(lines, "    "+opt+":")
			// Legacy build_config emitted ws-opts with its literal dict order
			// (path before headers); honour that fixed order, then any
			// remaining keys alphabetically for determinism.
			keys := optKeys(opt, sortedKeys(body))
			for _, key := range keys {
				value := body[key]
				switch t := value.(type) {
				case map[string]any:
					lines = append(lines, "      "+key+":")
					for _, subKey := range sortedKeys(t) {
						lines = append(lines, fmt.Sprintf("        %s: %s", subKey, yamlStr(asStr(t[subKey]))))
					}
				case []any:
					quoted := make([]string, 0, len(t))
					for _, v := range t {
						quoted = append(quoted, yamlStr(asStr(v)))
					}
					lines = append(lines, fmt.Sprintf("      %s: [%s]", key, strings.Join(quoted, ", ")))
				case bool:
					lines = append(lines, fmt.Sprintf("      %s: %v", key, t))
				default:
					lines = append(lines, fmt.Sprintf("      %s: %s", key, yamlStr(asStr(value))))
				}
			}
		}
	}
	lines = append(lines,
		"proxy-groups:",
		"  - name: AUTO",
		"    type: fallback",
		"    url: "+ProbeURL,
		fmt.Sprintf("    interval: %d", TestIntervalSecs),
		"    lazy: false",
		"    proxies:",
	)
	for _, node := range routing {
		lines = append(lines, "      - "+yamlStr(asStr(node["name"])))
	}
	lines = append(lines, "rules:", "  - MATCH,AUTO")
	return strings.Join(lines, "\n") + "\n"
}

func truthyNode(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return t == "true" || t == "1"
	default:
		return false
	}
}

func sortNodes(nodes []map[string]any, less func(a, b map[string]any) bool) {
	for i := 1; i < len(nodes); i++ {
		for j := i; j > 0 && less(nodes[j], nodes[j-1]); j-- {
			nodes[j], nodes[j-1] = nodes[j-1], nodes[j]
		}
	}
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sortStrings(keys)
	return keys
}

// optKeys fronts the known literal-order keys per option block, matching the
// legacy generated YAML (ws-opts: path then headers).
func optKeys(opt string, sorted []string) []string {
	var first []string
	switch opt {
	case "ws-opts":
		first = []string{"path", "headers"}
	case "grpc-opts":
		first = []string{"grpc-service-name"}
	default:
		return sorted
	}
	out := make([]string, 0, len(sorted))
	seen := map[string]bool{}
	for _, key := range first {
		if _, ok := seen[key]; !ok {
			if contains(sorted, key) {
				out = append(out, key)
				seen[key] = true
			}
		}
	}
	for _, key := range sorted {
		if !seen[key] {
			out = append(out, key)
		}
	}
	return out
}

func contains(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func sortStrings(items []string) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j] < items[j-1]; j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
}

func copyNodes(nodes []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(nodes))
	for _, node := range nodes {
		clone := map[string]any{}
		for key, value := range node {
			clone[key] = value
		}
		out = append(out, clone)
	}
	return out
}

func yamlStr(value string) string {
	escaped := strings.ReplaceAll(strings.ReplaceAll(value, "\\", "\\\\"), `"`, `\"`)
	return `"` + escaped + `"`
}

func decodeB64(value string) string {
	padded := value + strings.Repeat("=", (4-len(value)%4)%4)
	raw, err := base64Decode(padded)
	if err != nil {
		return ""
	}
	return string(raw)
}
