// Package subscription ports the legacy providers/subscription.py (P2 module
// #5, part 1): telling apart subscription URLs, base64 blobs, share links and
// direct proxies, and classifying what httpx can dial vs what needs a local
// converter. Fetch stays out of the core (Go http wiring lives with the
// egress client module); everything above the socket is here.
package subscription

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// NativeSchemes are the schemes a plain http client can dial (socks via an
// appropriate dialer).
var NativeSchemes = map[string]bool{"http": true, "https": true, "socks4": true, "socks5": true, "socks5h": true}

// ForeignSchemes exist in subscriptions but need an external core.
var ForeignSchemes = map[string]bool{
	"ss": true, "ssr": true, "trojan": true, "vmess": true, "vless": true,
	"hysteria": true, "hysteria2": true,
}

var (
	anySchemeRe = regexp.MustCompile(`^([a-zA-Z][a-zA-Z0-9+.-]*)://`)
	base64Re    = regexp.MustCompile(`^[A-Za-z0-9+/=_\-\s]+$`)
)

// ProxyEntry is one proxy found in a subscription.
type ProxyEntry struct {
	Name string
	Kind string
	Host string
	Port int
	// URL a plain client can dial; empty when the scheme needs a converter.
	URL    string
	Reason string
	Raw    string
}

// Usable reports whether the entry carries a dialable URL.
func (e ProxyEntry) Usable() bool { return e.URL != "" }

// Result is one subscription parse.
type Result struct {
	Entries []ProxyEntry
	Source  string
	Error   string
}

// Usable lists the dialable entries.
func (r *Result) Usable() []ProxyEntry {
	out := make([]ProxyEntry, 0, len(r.Entries))
	for _, e := range r.Entries {
		if e.Usable() {
			out = append(out, e)
		}
	}
	return out
}

// Skipped lists the not-dialable entries.
func (r *Result) Skipped() []ProxyEntry {
	out := make([]ProxyEntry, 0, len(r.Entries))
	for _, e := range r.Entries {
		if !e.Usable() {
			out = append(out, e)
		}
	}
	return out
}

func parsePort(text any) int {
	raw, ok := toString(text)
	if !ok {
		return 0
	}
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || value <= 0 || value >= 65536 {
		return 0
	}
	return value
}

func toString(v any) (string, bool) {
	switch t := v.(type) {
	case string:
		return t, true
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64), true
	case int:
		return strconv.Itoa(t), true
	case json.Number:
		return t.String(), true
	default:
		return "", false
	}
}

func decodeBase64(text string) string {
	compact := strings.Join(strings.Fields(text), "")
	if compact == "" || !base64Re.MatchString(compact) {
		return ""
	}
	padded := compact + strings.Repeat("=", (4-len(compact)%4)%4)
	for _, decoder := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
		raw, err := decoder.DecodeString(padded)
		if err != nil {
			continue
		}
		decoded := string(raw)
		if strings.Contains(decoded, "://") || strings.Contains(decoded, "\n") {
			return decoded
		}
	}
	return ""
}

func plainBase64(text string) string {
	compact := strings.Join(strings.Fields(text), "")
	if compact == "" || !base64Re.MatchString(compact) {
		return ""
	}
	padded := compact + strings.Repeat("=", (4-len(compact)%4)%4)
	for _, decoder := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
		if raw, err := decoder.DecodeString(padded); err == nil {
			return string(raw)
		}
	}
	return ""
}

// IsSubscriptionURL tells a fetchable link apart from a proxy that happens to
// be http(s): a proxy is scheme://[user:pass@]host:port with no path.
func IsSubscriptionURL(text string) bool {
	if strings.HasPrefix(text, "sub:") {
		return true
	}
	u, err := url.Parse(text)
	if err != nil {
		return false
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return false
	}
	path := u.EscapedPath()
	return path != "" && path != "/" || u.RawQuery != ""
}

// StripSubPrefix removes the "sub:" forcing prefix.
func StripSubPrefix(text string) (string, bool) {
	if strings.HasPrefix(text, "sub:") {
		return strings.TrimSpace(text[4:]), true
	}
	return text, false
}

// ParseShareLink classifies one share link.
func ParseShareLink(uri string) *ProxyEntry {
	text := strings.TrimSpace(uri)
	if text == "" {
		return nil
	}
	match := anySchemeRe.FindStringSubmatch(text)
	if match == nil {
		return nil
	}
	scheme := strings.ToLower(match[1])
	name := ""
	base := text
	if idx := strings.Index(text, "#"); idx >= 0 {
		if decoded, err := url.QueryUnescape(text[idx+1:]); err == nil {
			name = strings.TrimSpace(decoded)
		}
		base = text[:idx]
	}
	if NativeSchemes[scheme] {
		u, err := url.Parse(base)
		if err != nil {
			return nil
		}
		port := parsePort(u.Port())
		if u.Hostname() == "" || port == 0 {
			return nil
		}
		if name == "" {
			name = fmt.Sprintf("%s:%d", u.Hostname(), port)
		}
		return &ProxyEntry{Name: name, Kind: scheme, Host: u.Hostname(), Port: port, URL: base, Raw: text}
	}
	if ForeignSchemes[scheme] {
		host, port := foreignHostPort(base, scheme)
		if name == "" {
			hostOr := host
			if hostOr == "" {
				hostOr = "?"
			}
			name = fmt.Sprintf("%s:%s", scheme, hostOr)
		}
		return &ProxyEntry{
			Name: name, Kind: scheme, Host: host, Port: port,
			Reason: fmt.Sprintf("%s 不能由 httpx 直接拨号，需要本地转换器（mihomo / sing-box）把它转成 socks5", scheme),
			Raw:    text,
		}
	}
	return nil
}

func foreignHostPort(uri, scheme string) (string, int) {
	if scheme == "ssr" {
		body := strings.SplitN(strings.SplitN(uri, "://", 2)[1], "/", 2)[0]
		if decoded := decodeBase64(body); decoded != "" {
			parts := strings.Split(decoded, ":")
			if len(parts) >= 2 {
				return parts[0], parsePort(parts[1])
			}
		}
		return "", 0
	}
	if scheme == "vmess" || scheme == "vless" {
		body := strings.TrimSpace(strings.SplitN(strings.SplitN(uri, "://", 2)[1], "#", 2)[0])
		if decoded := plainBase64(body); decoded != "" && strings.Contains(decoded, `"add"`) {
			var node map[string]any
			if err := json.Unmarshal([]byte(decoded), &node); err == nil {
				add, _ := node["add"].(string)
				return add, parsePort(node["port"])
			}
		}
		if u, err := url.Parse(uri); err == nil {
			return u.Hostname(), parsePort(u.Port())
		}
		return "", 0
	}
	if u, err := url.Parse(uri); err == nil {
		return u.Hostname(), parsePort(u.Port())
	}
	return "", 0
}

// ParseClash converts a Clash/Mihomo proxies list into entries.
func ParseClash(document map[string]any) []ProxyEntry {
	rows, ok := document["proxies"].([]any)
	if !ok {
		return nil
	}
	out := []ProxyEntry{}
	for _, rowRaw := range rows {
		row, ok := rowRaw.(map[string]any)
		if !ok {
			continue
		}
		kind := strings.ToLower(strings.TrimSpace(asString(row["type"])))
		name := strings.TrimSpace(asString(row["name"]))
		host := strings.TrimSpace(asString(row["server"]))
		port := parsePort(row["port"])
		if kind == "" || host == "" || port == 0 {
			continue
		}
		if kind == "http" || kind == "https" || kind == "socks5" {
			if kind == "socks5" {
				auth := ""
				user := asString(row["username"])
				pass := asString(row["password"])
				if user != "" || pass != "" {
					auth = user + ":" + pass + "@"
				}
				if name == "" {
					name = fmt.Sprintf("%s:%d", host, port)
				}
				out = append(out, ProxyEntry{
					Name: name, Kind: "socks5", Host: host, Port: port,
					URL: "socks5://" + auth + host + ":" + strconv.Itoa(port), Raw: asString(row),
				})
				continue
			}
			tls := "http"
			if kind == "https" || truthy(row["tls"]) {
				tls = "https"
			}
			auth := ""
			user := asString(row["username"])
			pass := asString(row["password"])
			if user != "" || pass != "" {
				auth = user + ":" + pass + "@"
			}
			if name == "" {
				name = fmt.Sprintf("%s:%d", host, port)
			}
			out = append(out, ProxyEntry{
				Name: name, Kind: tls, Host: host, Port: port,
				URL: tls + "://" + auth + host + ":" + strconv.Itoa(port), Raw: asString(row),
			})
			continue
		}
		if name == "" {
			name = fmt.Sprintf("%s:%s:%d", kind, host, port)
		}
		out = append(out, ProxyEntry{
			Name: name, Kind: kind, Host: host, Port: port,
			Reason: fmt.Sprintf("Clash 节点类型 %q 不能由 httpx 直接拨号，需要本地转换器（mihomo / sing-box）", kind),
			Raw:    asString(row),
		})
	}
	return out
}

func asString(v any) string {
	s, _ := toString(v)
	return s
}

func truthy(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return t == "true" || t == "1"
	default:
		return false
	}
}

// ParseText parses a subscription body or inline list.
func ParseText(text, source string) Result {
	body := strings.TrimSpace(text)
	result := Result{Source: source}
	if body == "" {
		result.Error = "订阅内容为空"
		return result
	}
	if decoded := decodeBase64(body); decoded != "" {
		body = strings.TrimSpace(decoded)
	}
	if strings.Contains(body, "proxies:") || strings.HasPrefix(body, "---") {
		document, err := parseYAML(body)
		if err != nil {
			result.Error = "YAML 解析失败：" + err.Error()
			return result
		}
		entries := ParseClash(document)
		if len(entries) > 0 {
			result.Entries = entries
			return result
		}
		result.Error = "YAML 里没有可用的 proxies 节点"
		return result
	}
	for _, line := range strings.Split(body, "\n") {
		item := strings.TrimSpace(line)
		if item == "" || strings.HasPrefix(item, "#") {
			continue
		}
		if entry := ParseShareLink(item); entry != nil {
			result.Entries = append(result.Entries, *entry)
		}
	}
	if len(result.Entries) == 0 {
		result.Error = "没有解析到任何代理节点"
	}
	return result
}

// NeedsFetch tells whether this line is a subscription URL.
func NeedsFetch(line string) bool {
	text, forced := StripSubPrefix(strings.TrimSpace(line))
	if text == "" {
		return false
	}
	if forced {
		return true
	}
	return IsSubscriptionURL(text)
}

// SubscriptionTarget strips the sub: prefix.
func SubscriptionTarget(line string) string {
	target, _ := StripSubPrefix(strings.TrimSpace(line))
	return target
}
