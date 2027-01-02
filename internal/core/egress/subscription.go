package egress

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/subscription"
)

// ProbeURL is the echo endpoint; a variable so tests can point it at a local
// server instead of the public service.
var ProbeURL = DefaultProbeURL

// DefaultProbeTimeout is the legacy probe timeout in seconds.
const DefaultProbeTimeout = 10.0

// subscriptionFetchTimeout is the legacy subscription.fetch default (20 s).
const subscriptionFetchTimeout = 20.0

// ExpandSubscriptions fetches every container slot (a spec with subscription
// lines) and registers its dialable entries as "<id>#1", "<id>#2" … exits,
// mirroring legacy EgressPool.expand_subscriptions:
//
//   - stale children of the container are dropped first, so an account bound
//     to a node the subscription no longer carries fails loudly instead of
//     dialling last week's node; per-node overrides survive re-expansion:
//     a renamed child keeps its label, a disabled child stays disabled;
//   - each subscription line is either a fetchable URL (downloaded with the
//     subscription UA) or an inline proxy/share link parsed directly;
//   - entries the gateway cannot dial (ss/ssr/vmess/vless…) and per-line
//     errors are reported under "skipped"/"errors" rather than dropped
//     silently;
//   - only names one container to re-expand (the console saves one slot at a
//     time); "" expands every container.
//
// The report maps each expanded container id to {"slots": [...],
// "skipped": [...], "errors": [...]} in registration order.
func (p *Pool) ExpandSubscriptions(only string) map[string]any {
	report := map[string]any{}
	for _, spec := range p.All() {
		if len(spec.Subscription) == 0 {
			continue
		}
		if only != "" && spec.ID != only {
			continue
		}
		entries := []subscription.ProxyEntry{}
		skipped := []string{}
		errorsList := []string{}
		for _, line := range spec.Subscription {
			var result subscription.Result
			if subscription.NeedsFetch(line) {
				result = subscription.Fetch(line, subscriptionFetchTimeout, spec.Proxy)
			} else {
				result = subscription.ParseText(line, "inline")
			}
			entries = append(entries, result.Usable()...)
			for _, entry := range result.Skipped() {
				skipped = append(skipped, entry.Name)
			}
			if result.Error != "" {
				errorsList = append(errorsList, result.Error)
			}
		}

		p.mu.Lock()
		previous := map[string]EgressSpec{}
		for _, other := range p.order {
			if child, ok := p.specs[other]; ok && child.Parent == spec.ID {
				previous[child.ID] = child
			}
		}
		for childID := range previous {
			delete(p.specs, childID)
		}
		kept := make([]string, 0, len(p.order))
		for _, id := range p.order {
			if _, ok := p.specs[id]; ok {
				kept = append(kept, id)
			}
		}
		p.order = kept
		// A child id already present in the pool (for example a previously
		// expanded child reloaded from the slot store, which does not persist
		// Parent) keeps its original position in the registration order; a
		// dict assignment in legacy never moves an existing key.
		inOrder := make(map[string]bool, len(p.order))
		for _, id := range p.order {
			inOrder[id] = true
		}
		slots := make([]string, 0, len(entries))
		for index, entry := range entries {
			slot := fmt.Sprintf("%s#%d", spec.ID, index+1)
			label := entry.Name
			if label == "" {
				label = slot
			}
			enabled := true
			if old, existed := previous[slot]; existed {
				if old.Label != "" {
					label = old.Label
				}
				enabled = old.Enabled
			}
			child := EgressSpec{
				ID:      slot,
				Proxy:   entry.URL,
				Label:   label,
				Enabled: enabled,
				Parent:  spec.ID,
				Origin:  "runtime",
			}
			p.specs[slot] = child
			if !inOrder[slot] {
				p.order = append(p.order, slot)
				inOrder[slot] = true
			}
			slots = append(slots, slot)
		}
		p.mu.Unlock()

		report[spec.ID] = map[string]any{
			"slots":   slots,
			"skipped": skipped,
			"errors":  errorsList,
		}
	}
	return report
}

// probeTransport builds the client transport for one exit: its own proxy when
// the spec declares one (never the environment's), and the declared local
// address as the dialer's source IP.
func probeTransport(spec EgressSpec) (*http.Transport, error) {
	transport := &http.Transport{Proxy: nil}
	if spec.Proxy != "" {
		parsed, err := url.Parse(spec.Proxy)
		if err != nil {
			return nil, err
		}
		transport.Proxy = http.ProxyURL(parsed)
	}
	if spec.LocalAddress != "" {
		ip := net.ParseIP(spec.LocalAddress)
		if ip == nil {
			return nil, fmt.Errorf("invalid local_address %q", spec.LocalAddress)
		}
		dialer := &net.Dialer{LocalAddr: &net.TCPAddr{IP: ip}, Timeout: 30 * time.Second}
		transport.DialContext = dialer.DialContext
	}
	return transport, nil
}

// Probe asks an echo service which address this exit uses. It is the only
// honest way to prove two accounts are isolated: the declared proxy can be
// identical by mistake, the observed address cannot.
//
// The result carries egress_id, ok, ip, latency_ms and error. Resolution
// failures, transport failures and HTTP status >= 400 answer ok=false with the
// legacy wording (resolution errors verbatim, "HTTP <code>" for bad statuses,
// the Go transport error text for network failures). timeout <= 0 uses the
// legacy 10 s default. ProbeURL selects the echo endpoint.
func (p *Pool) Probe(egressID, proxy string, timeout float64) map[string]any {
	if timeout <= 0 {
		timeout = DefaultProbeTimeout
	}
	started := time.Now()
	elapsed := func() int64 { return time.Since(started).Milliseconds() }
	failure := func(id string, err error) map[string]any {
		return map[string]any{"egress_id": id, "ok": false, "ip": "", "latency_ms": elapsed(), "error": err.Error()}
	}

	spec, err := p.Resolve(egressID, proxy)
	if err != nil {
		id := strings.TrimSpace(egressID)
		if id == "" {
			id = DIRECT
		}
		return failure(id, err)
	}
	transport, err := probeTransport(spec)
	if err != nil {
		return failure(spec.ID, err)
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   time.Duration(timeout * float64(time.Second)),
		// Legacy probe's client sets follow_redirects=False: a 3xx answer is
		// returned as-is (status < 400, likely empty body), never followed.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	response, err := client.Get(ProbeURL)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) && urlErr.Err != nil {
			// Report the transport error itself rather than the wrapper's
			// "Get \"url\": " prefix (closer to the legacy httpx message).
			return failure(spec.ID, urlErr.Err)
		}
		return failure(spec.ID, err)
	}
	defer response.Body.Close()
	if response.StatusCode >= 400 {
		return failure(spec.ID, fmt.Errorf("HTTP %d", response.StatusCode))
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return failure(spec.ID, err)
	}
	return map[string]any{
		"egress_id":  spec.ID,
		"ok":         true,
		"ip":         ExtractIP(string(body)),
		"latency_ms": elapsed(),
		"error":      "",
	}
}
