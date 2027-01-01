package httpd

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/xincen0725/token-freedom/internal/core/apikeys"
	"github.com/xincen0725/token-freedom/internal/core/inject"
	"github.com/xincen0725/token-freedom/internal/service"
)

// injectionStore returns the server's injection store (legacy
// _injection_store: 503 when uninitialised).
func (s *Server) injectionStore() *inject.Store {
	if s.Registry == nil || s.Registry.InjectionPath == "" {
		if s.Settings == nil {
			return nil
		}
	}
	if s.Registry != nil {
		path := s.Registry.InjectionPath
		if path == "" {
			path = defaultInjectionFile(s.Registry.StateDir)
		}
		return service.ForInjectionStore(path)
	}
	if s.Settings != nil {
		return service.ForInjectionStore(defaultInjectionFile(""))
	}
	return nil
}

func defaultInjectionFile(stateDir string) string {
	if stateDir != "" {
		return joinPath(stateDir, "injection.json")
	}
	return "data/injection.json"
}

func joinPath(a, b string) string {
	if len(a) > 0 && (a[len(a)-1] == '/' || a[len(a)-1] == '\\') {
		return a + b
	}
	return a + "/" + b
}

func (s *Server) scopeChoices() map[string]any {
	keys := []map[string]string{}
	if store := s.consoleKeyStore(); store != nil {
		for _, key := range store.List() {
			label := key.Label
			if label == "" {
				label = key.Masked()
			}
			keys = append(keys, map[string]string{"id": key.ID, "label": label})
		}
	}
	for _, raw := range s.Config.APIKeys {
		keys = append(keys, map[string]string{"id": apikeys.ScopeID(raw), "label": "配置密钥"})
	}
	platforms := []string{}
	seen := map[string]bool{}
	if s.Registry != nil {
		for _, provider := range s.Registry.Config {
			if provider.Platform != "" && !seen[provider.Platform] {
				seen[provider.Platform] = true
				platforms = append(platforms, provider.Platform)
			}
		}
	}
	sortStrings(platforms)
	return map[string]any{"keys": keys, "platforms": platforms}
}

func sortStrings(items []string) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j] < items[j-1]; j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
}

func (s *Server) handleInjectionGet(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	store := s.injectionStore()
	if store == nil {
		writeErr(w, http.StatusServiceUnavailable, "注入设置未初始化", "server_error", "settings_unavailable")
		return
	}
	slots := make([]map[string]string, 0, len(inject.Slots))
	for _, slot := range inject.Slots {
		slots = append(slots, map[string]string{"id": slot, "label": inject.SlotLabels[slot]})
	}
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{
		"blocks":   inject.ToPayload(store.Blocks()),
		"examples": inject.Examples(),
		"slots":    slots,
		"limits": map[string]any{
			"max_blocks": inject.MaxBlocks, "max_body_chars": inject.MaxBodyChars,
		},
		"choices": s.scopeChoices(),
	})
}

func readJSONObjectBody(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil || payload == nil {
		writeErr(w, http.StatusBadRequest, "请求体必须是 JSON", "invalid_request_error", "invalid_request")
		return nil, false
	}
	return payload, true
}

func (s *Server) handleInjectionPreview(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	payload, ok := readJSONObjectBody(w, r)
	if !ok {
		return
	}
	blocks := inject.CoerceBlocks(nonNilList(payload["blocks"]))
	platform := pyStringOf(payload["platform"])
	keyID := pyStringOf(payload["key_id"])
	sample := pyStringOf(payload["client_sample"])
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, inject.Preview(blocks, platform, keyID, sample))
}

func (s *Server) handleInjectionSave(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	store := s.injectionStore()
	if store == nil {
		writeErr(w, http.StatusServiceUnavailable, "注入设置未初始化", "server_error", "settings_unavailable")
		return
	}
	payload, ok := readJSONObjectBody(w, r)
	if !ok {
		return
	}
	blocks := inject.CoerceBlocks(nonNilList(payload["blocks"]))
	saved := store.Replace(blocks)
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{
		"ok": true, "blocks": inject.ToPayload(saved), "count": len(saved),
	})
}

func (s *Server) handleInjectionDelete(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	store := s.injectionStore()
	if store == nil {
		writeErr(w, http.StatusServiceUnavailable, "注入设置未初始化", "server_error", "settings_unavailable")
		return
	}
	blockID := r.URL.Query().Get("block_id")
	saved := store.Delete(blockID)
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{"ok": true, "blocks": inject.ToPayload(saved)})
}

func nonNilList(value any) any {
	if value == nil {
		return []any{}
	}
	return value
}

func pyStringOf(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	raw, _ := json.Marshal(value)
	return string(raw)
}
