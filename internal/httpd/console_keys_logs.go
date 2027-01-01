package httpd

import (
	"net/http"

	"github.com/xincen0725/token-freedom/internal/core/logbuffer"
)

// handleConsoleKeyCreate mirrors legacy console_key_create
// (POST /api/console/keys?label=): mint a key, returning the plaintext once.
func (s *Server) handleConsoleKeyCreate(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	store := s.consoleKeyStore()
	if store == nil {
		writeHTTPException(w, http.StatusServiceUnavailable, "密钥存储未初始化")
		return
	}
	key := store.Create(queryLast(r, "label"))
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{"ok": true, "key": key.ToDict(true)})
}

// handleConsoleKeyRevoke mirrors legacy console_key_revoke
// (DELETE /api/console/keys/{key_id}): 404 when nothing matched.
func (s *Server) handleConsoleKeyRevoke(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	store := s.consoleKeyStore()
	if store == nil {
		writeHTTPException(w, http.StatusServiceUnavailable, "密钥存储未初始化")
		return
	}
	if !store.Revoke(r.PathValue("key_id")) {
		writeHTTPException(w, http.StatusNotFound, "密钥不存在")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{"ok": true})
}

// handleConsoleLogs mirrors legacy console_logs (GET /api/console/logs):
// recent gateway log lines, newest last. limit is a FastAPI int query param
// (invalid integer -> 422); level is a plain str passed to recent_logs.
func (s *Server) handleConsoleLogs(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	limit := 200
	if values, present := r.URL.Query()["limit"]; present && len(values) > 0 {
		raw := values[len(values)-1]
		parsed, ok := parseIntStrict(raw)
		if !ok {
			writeErr(w, http.StatusUnprocessableEntity,
				"Input should be a valid integer, unable to parse string as an integer",
				"validation_error", "unprocessable_entity")
			return
		}
		limit = parsed
	}
	level := queryLast(r, "level")
	ring := s.Logs
	if ring == nil {
		ring = logbuffer.Default
	}
	rows := ring.RecentLogs(limit, level)
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{
		"logs":  rows,
		"count": len(rows),
	})
}
