package httpd

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/egress"
)

// egressConsoleCtx resolves the live egress pool and its runtime-slot store
// the way the gateway wires them at startup: config slots come from the
// providers file's [[egress]] tables, runtime slots from
// <state_dir>/egress_slots.json. The pair is built once per Server and kept
// for the process lifetime (legacy app.state.egress): expanded children are
// real registry entries carrying their Parent, so deleting a container
// removes them, exactly like the long-lived legacy pool. Go has no egress
// bridge, so callers treat the converter fields as "no bridge in this
// process".
type egressConsoleCtx struct {
	pool  *egress.Pool
	store *egress.SlotStore
}

func (s *Server) egressConsole(w http.ResponseWriter, r *http.Request) (*egressConsoleCtx, bool) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return nil, false
	}
	if s.Registry == nil {
		writeHTTPException(w, http.StatusServiceUnavailable, "出口池未初始化")
		return nil, false
	}
	s.egressMu.Lock()
	defer s.egressMu.Unlock()
	if s.egressState != nil {
		return s.egressState, true
	}
	slotsPath := joinPath(s.Registry.StateDir, "egress_slots.json")
	pool, _, err := egress.BuildPool(s.Config.ProvidersFile, slotsPath)
	if err != nil || pool == nil {
		writeHTTPException(w, http.StatusServiceUnavailable, "出口池未初始化")
		return nil, false
	}
	s.egressState = &egressConsoleCtx{pool: pool, store: egress.NewSlotStore(slotsPath)}
	return s.egressState, true
}

// runtimeSpecs lists the runtime-origin slots the store persists (config and
// expanded children alike — children are saved as runtime rows just like
// legacy EgressSlotStore.save).
func (c *egressConsoleCtx) runtimeSpecs() []egress.EgressSpec {
	out := []egress.EgressSpec{}
	for _, spec := range c.pool.All() {
		if spec.Origin == "runtime" {
			out = append(out, spec)
		}
	}
	return out
}

// egressSubscriptionLines mirrors the legacy payload.get("subscription")
// handling: absent or null inherits the existing slot's lines; a string is
// split into non-empty trimmed lines; a list is trimmed element-wise; any
// other shape is empty.
func egressSubscriptionLines(raw any, present bool, existing *egress.EgressSpec) []string {
	if !present || raw == nil {
		if existing != nil {
			return append([]string{}, existing.Subscription...)
		}
		return []string{}
	}
	out := []string{}
	switch typed := raw.(type) {
	case string:
		normalized := strings.ReplaceAll(typed, "\r\n", "\n")
		normalized = strings.ReplaceAll(normalized, "\r", "\n")
		for _, line := range strings.Split(normalized, "\n") {
			if text := strings.TrimSpace(line); text != "" {
				out = append(out, text)
			}
		}
	case []any:
		for _, item := range typed {
			if text := strings.TrimSpace(pyTrim(item)); text != "" {
				out = append(out, text)
			}
		}
	}
	return out
}

// egressTextField is the legacy partial-save rule for label / local_address /
// parent: a key present in the payload (even empty) wins; when absent an
// existing slot keeps its value; a new slot starts empty.
func egressTextField(payload map[string]any, key string, hasExisting bool, current string) string {
	if _, present := payload[key]; present || !hasExisting {
		return pyTrim(payload[key])
	}
	return current
}

// handleConsoleEgressSlotSave mirrors legacy console_egress_slot_save
// (POST /api/console/egress/slots): create or replace one runtime exit slot.
// config.toml slots are refused; a partial save (rename, enabled flip, inline
// node edit) keeps the fields it does not carry (keep_proxy keeps the stored
// address, absent label/local_address/parent/enabled keep the existing
// values, absent subscription keeps the recorded lines); a changed or fresh
// subscription — or any re-enable — expands the container immediately and
// reports what was expanded. The slot store is rewritten with the runtime
// slots afterwards.
func (s *Server) handleConsoleEgressSlotSave(w http.ResponseWriter, r *http.Request) {
	ctx, ok := s.egressConsole(w, r)
	if !ok {
		return
	}
	payload, ok := readMemoryJSONBody(w, r)
	if !ok {
		return
	}
	slotID := strings.TrimSpace(pyTrim(payload["id"]))
	if slotID == "" {
		writeHTTPException(w, http.StatusBadRequest, "id 不能为空")
		return
	}
	existing, hasExisting := ctx.pool.Get(slotID)
	if hasExisting && existing.Origin == "config" {
		// Legacy raises EgressError outside its try/except here, so the
		// generic exception handler answers the 500 internal_error envelope.
		writeErr(w, http.StatusInternalServerError, "internal server error", "server_error", "internal_error")
		return
	}
	proxy := pyTrim(payload["proxy"])
	if truthyJS(payload["keep_proxy"]) && hasExisting {
		proxy = existing.Proxy
	}
	rawSubscription, subscriptionPresent := payload["subscription"]
	var existingPtr *egress.EgressSpec
	if hasExisting {
		existingPtr = &existing
	}
	subscription := egressSubscriptionLines(rawSubscription, subscriptionPresent, existingPtr)
	label := egressTextField(payload, "label", hasExisting, existing.Label)
	localAddress := egressTextField(payload, "local_address", hasExisting, existing.LocalAddress)
	parent := egressTextField(payload, "parent", hasExisting, existing.Parent)
	enabled := true
	if hasExisting {
		enabled = existing.Enabled
	}
	if raw, present := payload["enabled"]; present {
		enabled = truthyJS(raw)
	}
	spec, err := egress.NewSpec(slotID, proxy, localAddress,
		egress.WithLabel(label), egress.WithEnabled(enabled),
		egress.WithSubscription(subscription), egress.WithParent(parent),
		egress.WithOrigin("runtime"))
	if err != nil {
		writeHTTPException(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := ctx.pool.Upsert(spec); err != nil {
		writeHTTPException(w, http.StatusBadRequest, err.Error())
		return
	}
	// No egress bridge in this process: nothing to park or reclaim.
	parked := false
	report := map[string]any{}
	subscriptionRowsPresent := subscriptionPresent && rawSubscription != nil
	linksChanged := subscriptionRowsPresent || !hasExisting
	if len(subscription) > 0 && (spec.Enabled || linksChanged) {
		report = ctx.pool.ExpandSubscriptions(slotID)
	}
	if err := ctx.store.Save(ctx.runtimeSpecs()); err != nil {
		writeHTTPException(w, http.StatusInternalServerError, fmt.Sprintf("槽位已生效但写入失败：%v", err))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{
		"ok":             true,
		"slot":           spec.Describe(),
		"egress":         ctx.pool.Describe(),
		"expanded":       report,
		"converter":      "",
		"converter_slot": "",
		"parked":         parked,
	})
}

// handleConsoleEgressSlotDelete mirrors legacy console_egress_slot_delete
// (DELETE /api/console/egress/slots/{slot_id}): remove one runtime slot (a
// container's children go with it), rewrite the slot store and answer the new
// pool table. A config.toml slot is refused with 400; an unknown id is 404.
func (s *Server) handleConsoleEgressSlotDelete(w http.ResponseWriter, r *http.Request) {
	ctx, ok := s.egressConsole(w, r)
	if !ok {
		return
	}
	slotID := r.PathValue("slot_id")
	removed, err := ctx.pool.Remove(slotID)
	if err != nil {
		// The only refusal Remove returns is the config.toml one; legacy
		// formats the id with Python repr (single quotes).
		writeHTTPException(w, http.StatusBadRequest, fmt.Sprintf("出口槽 '%s' 来自 config.toml，不能在控制台删除", strings.TrimSpace(slotID)))
		return
	}
	if !removed {
		writeHTTPException(w, http.StatusNotFound, fmt.Sprintf("出口槽 '%s' 不存在", slotID))
		return
	}
	// No egress bridge in this process: nothing to release.
	if err := ctx.store.Save(ctx.runtimeSpecs()); err != nil {
		// Legacy does not catch the OSError here: generic 500 envelope.
		writeErr(w, http.StatusInternalServerError, "internal server error", "server_error", "internal_error")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{"ok": true, "egress": ctx.pool.Describe()})
}
