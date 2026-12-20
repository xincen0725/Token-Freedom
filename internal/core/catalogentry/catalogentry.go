// Package catalogentry ports the ModelEntry.to_openai serialiser (legacy
// providers/catalog.py): the exact field library a /v1/models entry carries
// — the six fixed fields plus every volunteered key the upstream named.
// The aggregated live catalog itself lands with the P4-c provider loading
// surface; this package pins the per-entry wire shape now so the diff test
// can hold it steady until then.
package catalogentry

// Entry is one aggregated model row.
type Entry struct {
	ID         string
	ProviderID string
	Platform   string
	Realm      string
	OwnedBy    string
	Raw        map[string]any
}

// VolunteeredKeys is the ordered key list legacy to_openai copies from raw
// into the entry: the real limits a client that understands them reads.
var VolunteeredKeys = []string{
	"created",
	"context_length",
	"context_window",
	"max_input_tokens",
	"max_output_tokens",
	"display_name",
	"supports_image",
	"supports_vision",
	"supports_tool_call",
	"supports_reasoning",
	"reasoning_efforts",
	"reasoning_efforts_extra",
	"default_reasoning_effort",
	"can_disable_thinking",
	"context_options",
	"price_factor",
	"upstream_model",
	"promotion",
	"is_free",
}

// ToOpenAI serialises the entry the legacy way: fixed fields first, then
// each volunteered key whose value is not nil/absent. Insertion order is
// preserved by returning a map, but callers that need the wire order use
// WireOrder.
func (e Entry) ToOpenAI() map[string]any {
	out := map[string]any{
		"id":       e.ID,
		"object":   "model",
		"owned_by": e.OwnedBy,
		"provider": e.ProviderID,
		"platform": e.Platform,
		"realm":    e.Realm,
	}
	for _, key := range VolunteeredKeys {
		value, found := e.Raw[key]
		if !found || value == nil {
			continue
		}
		out[key] = value
	}
	return out
}

// SnapshotToOpenAI renders the /v1/models payload: object "list", data
// entries, plus the optional errors map only when it has entries — exactly
// the legacy CatalogSnapshot.to_openai conditional.
func SnapshotToOpenAI(entries []Entry, errors map[string]string) map[string]any {
	data := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		data = append(data, entry.ToOpenAI())
	}
	payload := map[string]any{
		"object": "list",
		"data":   data,
	}
	if len(errors) > 0 {
		payload["errors"] = errors
	}
	return payload
}
