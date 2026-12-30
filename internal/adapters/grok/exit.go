package grok

import (
	"log"
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/egress"
)

// Exit is the network path one request leaves through: a proxy URL, a
// local source address, or both empty for the host's own connection.
type Exit struct {
	Proxy        string
	LocalAddress string
}

// Client exit wiring (legacy GrokNativeClient.egress / provider.proxy /
// provider.egress_id). Zero values mean "no pool wired", "no provider
// proxy" and "no provider slot".

// FirstSlotProxy is legacy _first_slot_proxy: the first enabled bridged slot
// in registration order, skipping direct and containers. A stale provider
// slot degrades to this rather than to a direct connection.
func FirstSlotProxy(pool *egress.Pool) string {
	if pool == nil {
		return ""
	}
	for _, row := range pool.All() {
		if row.ID == "" || row.ID == egress.DIRECT {
			continue
		}
		if row.IsDirect() || !row.Enabled {
			continue
		}
		spec, err := pool.Resolve(row.ID, "")
		if err != nil {
			continue
		}
		if spec.Proxy != "" {
			log.Printf("grok: configured egress missing; using slot %q", row.ID)
			return spec.Proxy
		}
	}
	return ""
}

// ProviderProxyFor is legacy _provider_proxy: resolve the provider-level
// exit to a proxy string. With no pool wired only the inline proxy counts.
// With a pool and no slot/inline declared, or when the named slot cannot be
// resolved, the first usable slot wins over a direct connection.
func ProviderProxyFor(pool *egress.Pool, inline, slot string) string {
	inline = strings.TrimSpace(inline)
	slot = strings.TrimSpace(slot)
	if pool == nil {
		return inline
	}
	if slot == "" && inline == "" {
		return FirstSlotProxy(pool)
	}
	spec, err := pool.Resolve(slot, inline)
	if err != nil {
		log.Printf("grok: egress %q unusable (%v); using another slot", slotOrInline(slot, inline), err)
		return FirstSlotProxy(pool)
	}
	return spec.Proxy
}

func slotOrInline(slot, inline string) string {
	if slot != "" {
		return slot
	}
	return inline
}

// ExitForAccount is legacy _exit_for: the account's own proxy wins, else the
// first sibling proxy in pool order, else the provider-level exit.
func ExitForAccount(account Account, siblings []Account, pool *egress.Pool, providerProxy, providerEgressID string) string {
	if account.Proxy != "" {
		return account.Proxy
	}
	for _, other := range siblings {
		if other.Proxy != "" {
			return other.Proxy
		}
	}
	return ProviderProxyFor(pool, providerProxy, providerEgressID)
}

// siblingAccounts returns the pool rows seen for exit inheritance: the
// dispatcher's live rows when wired, else the state pool's rows.
func (c *Client) siblingAccounts() []Account {
	if c.Siblings != nil {
		return c.Siblings()
	}
	if c.Pool != nil {
		return c.Pool.Accounts()
	}
	return nil
}

// ExitFor resolves the proxy an account should leave through (legacy
// _exit_for), used by renewal and by the chat fallback.
func (c *Client) ExitFor(account Account) string {
	return ExitForAccount(account, c.siblingAccounts(), c.Egress, c.ProviderProxy, c.ProviderEgressID)
}

// ResolveExit is legacy _client's exit choice.
//
// With an egress pool wired the account's own declaration is resolved
// through it (inline proxy wins over the slot; an account declaring neither
// resolves to the direct exit). Only when that resolution fails does the
// client fall back to ExitFor — the same ladder renewal uses. With no pool
// wired, ExitFor is the whole answer.
func (c *Client) ResolveExit(account Account) Exit {
	if c.Egress != nil {
		spec, err := c.Egress.Resolve(account.EgressID, account.Proxy)
		if err == nil {
			return Exit{Proxy: spec.Proxy, LocalAddress: spec.LocalAddress}
		}
		label := account.EgressID
		if label == "" {
			label = account.Proxy
		}
		uid := account.UID
		if len(uid) > 8 {
			uid = uid[:8]
		}
		log.Printf("grok: egress %q unusable for %s (%v); going direct", label, uid, err)
	}
	return Exit{Proxy: c.ExitFor(account)}
}

// ExitFor resolves the exit a live row's renewal leaves through: the row's
// own proxy, else a sibling's proxy, else the provider-level exit (inline,
// slot, or first usable slot). Legacy renew_account(proxy=self._exit_for(account)).
func (d *PoolDispatcher) ExitFor(account *Account) Exit {
	snapshot := account.Snapshot()
	siblings := d.exitSiblings()
	proxy := ExitForAccount(snapshot, siblings, d.Egress, d.ProviderProxy, d.ProviderEgressID)
	return Exit{Proxy: proxy}
}

// Accounts returns the live rows this dispatcher adopted (same order as the
// state pool). Rows are the shared pointers a renewal mutates in place.
func (d *PoolDispatcher) Accounts() []*Account { return d.accounts }

// exitSiblings snapshots every live row for exit inheritance.
func (d *PoolDispatcher) exitSiblings() []Account {
	if d == nil {
		return nil
	}
	out := make([]Account, 0, len(d.accounts))
	for _, account := range d.accounts {
		out = append(out, account.Snapshot())
	}
	return out
}
