// Package egress ports the legacy providers/egress.py + egress_bind.py +
// egress_store.py (P2 module #4): per-account exit isolation. Default is
// direct (the host's own connection); isolation is opt-in via [[egress]]
// slots, inline proxies, or local source addresses. The client-carrying
// parts of legacy EgressPool stay out of this core package — Go's http
// client wiring belongs to the sidecar module (#5); the resolution rules,
// validation, redaction, slot registry, binding writer and store live here.
package egress

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// DIRECT is the reserved id for "no proxy, host's own address".
const DIRECT = "direct"

// DefaultProbeURL asks an echo service which address an exit uses.
const DefaultProbeURL = "https://myip.ipip.net"

// DefaultTimeout is the default per-request timeout.
const DefaultTimeout = 120.0

var proxySchemes = map[string]bool{
	"http": true, "https": true, "socks4": true, "socks5": true, "socks5h": true,
}

// EgressError is raised when an account's declared exit cannot be honoured.
type EgressError struct{ msg string }

func (e *EgressError) Error() string { return e.msg }

func egressErrf(format string, args ...any) error {
	return &EgressError{msg: fmt.Sprintf(format, args...)}
}

// Redact strips proxy credentials and keeps the exit distinguishable.
func Redact(proxy string) string {
	text := strings.TrimSpace(proxy)
	if text == "" {
		return ""
	}
	u, err := url.Parse(text)
	if err != nil {
		return "<invalid>"
	}
	hostname := u.Hostname()
	if hostname == "" {
		return "<invalid>"
	}
	if strings.Contains(hostname, ":") { // IPv6 literal
		hostname = "[" + hostname + "]"
	}
	if u.Port() != "" {
		hostname = hostname + ":" + u.Port()
	}
	if u.User != nil {
		hostname = "***@" + hostname
	}
	return buildRedacted(u, hostname)
}

func buildRedacted(u *url.URL, host string) string {
	userinfo := u.User
	port := u.Port()
	scheme := u.Scheme
	path := u.EscapedPath()
	query := u.RawQuery
	fragment := u.Fragment
	_ = userinfo
	_ = port
	if scheme == "" {
		scheme = "http"
	}
	base := scheme + "://" + host + path
	if query != "" {
		base += "?" + query
	}
	if fragment != "" {
		base += "#" + fragment
	}
	return base
}

// EgressSpec is one exit slot: a proxy URL or a local source address
// (never both).
type EgressSpec struct {
	ID           string
	Proxy        string
	LocalAddress string
	Label        string
	Enabled      bool
	// Subscription lines (URL / base64 / share link / direct proxy). A slot
	// with these and no Proxy is a container: it expands into <id>#1, <id>#2
	// at startup and is never dialled itself.
	Subscription []string
	// Parent is the container id this spec was expanded from; "" otherwise.
	Parent string
	// Origin is "config" (from config.toml, not editable) or "runtime"
	// (console-created, fully editable).
	Origin string
}

// NewSpec validates one slot and returns it. The DIRECT id is reserved, a
// proxy and local address are mutually exclusive, proxy schemes are
// checked, and a local address must be an IP literal.
func NewSpec(id, proxy, localAddress string, opts ...SpecOption) (EgressSpec, error) {
	slot := strings.TrimSpace(id)
	if slot == "" {
		return EgressSpec{}, egressErrf("egress id is required")
	}
	if slot == DIRECT {
		return EgressSpec{}, egressErrf("egress id %q is reserved for the host's own connection", DIRECT)
	}
	proxy = strings.TrimSpace(proxy)
	localAddress = strings.TrimSpace(localAddress)
	if proxy != "" && localAddress != "" {
		return EgressSpec{}, egressErrf("egress %q: proxy and local_address are mutually exclusive", slot)
	}
	if proxy != "" {
		u, err := url.Parse(proxy)
		if err != nil || !proxySchemes[u.Scheme] {
			scheme := "(none)"
			if u != nil && u.Scheme != "" {
				scheme = u.Scheme
			}
			return EgressSpec{}, egressErrf("egress %q: unsupported proxy scheme %q", slot, scheme)
		}
		if u.Hostname() == "" {
			return EgressSpec{}, egressErrf("egress %q: proxy has no host", slot)
		}
	}
	if localAddress != "" {
		if net.ParseIP(localAddress) == nil {
			return EgressSpec{}, egressErrf("egress %q: local_address must be an IP literal", slot)
		}
	}
	spec := EgressSpec{ID: slot, Proxy: proxy, LocalAddress: localAddress, Enabled: true}
	for _, opt := range opts {
		opt(&spec)
	}
	return spec, nil
}

// SpecOption tailors a spec (label/enabled/subscription/parent/origin).
type SpecOption func(*EgressSpec)

func WithLabel(label string) SpecOption   { return func(s *EgressSpec) { s.Label = label } }
func WithEnabled(enabled bool) SpecOption { return func(s *EgressSpec) { s.Enabled = enabled } }
func WithSubscription(lines []string) SpecOption {
	return func(s *EgressSpec) { s.Subscription = lines }
}
func WithParent(parent string) SpecOption { return func(s *EgressSpec) { s.Parent = parent } }
func WithOrigin(origin string) SpecOption { return func(s *EgressSpec) { s.Origin = origin } }

// IsDirect reports whether the slot is the host's own connection.
func (s EgressSpec) IsDirect() bool { return s.Proxy == "" && s.LocalAddress == "" }

// Redacted returns the credential-free rendering of the proxy.
func (s EgressSpec) Redacted() string { return Redact(s.Proxy) }

// Describe renders the console-facing row for this slot.
func (s EgressSpec) Describe() map[string]any {
	return map[string]any{
		"id":            s.ID,
		"label":         s.Label,
		"enabled":       s.Enabled,
		"direct":        s.IsDirect(),
		"proxy":         s.Redacted(),
		"local_address": s.LocalAddress,
		"origin":        s.Origin,
		"subscription":  s.Subscription,
		"parent":        s.Parent,
		"editable":      s.Origin == "runtime",
	}
}

// DirectSpec returns the reserved direct exit.
func DirectSpec() EgressSpec {
	return EgressSpec{ID: DIRECT, Enabled: true, Origin: "direct", Subscription: []string{}}
}

// AccountEgress reads (egress_id, proxy) from an account file. Both
// spellings are accepted because the account files came from three
// different clients; egressId is what the desktop exports use.
func AccountEgress(data map[string]any) (string, string) {
	if data == nil {
		return "", ""
	}
	slot, _ := data["egress_id"].(string)
	if slot == "" {
		alt, _ := data["egressId"].(string)
		slot = alt
	}
	proxy, _ := data["proxy"].(string)
	return strings.TrimSpace(slot), strings.TrimSpace(proxy)
}
