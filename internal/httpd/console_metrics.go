package httpd

import (
	"net/http"
	"path/filepath"
	"strconv"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/observability"
)

// usageDir is the ledger directory the metrics and request-log endpoints
// read: <state_dir>/usage, the legacy storage.ledger_usage_dir. Empty when
// no state dir is configured (the endpoints then answer empty aggregates,
// the same shape a gateway with no traffic since boot returns).
func (s *Server) usageDir() string {
	if s.Config.StateDir == "" {
		return ""
	}
	return filepath.Join(s.Config.StateDir, "usage")
}

// handleConsoleMetrics mirrors GET /api/console/metrics: the observability
// snapshot over a bounded window, with the provider cooldown map and the
// configured provider ids wired in.
func (s *Server) handleConsoleMetrics(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	window := 3600
	if raw := r.URL.Query().Get("window"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil {
			window = parsed
		}
	}
	if window < 60 {
		window = 60
	}
	if window > 7*24*3600 {
		window = 7 * 24 * 3600
	}
	cooling := map[string]string{}
	providerIDs := []string{}
	if s.Registry != nil {
		cooling = s.Registry.CoolingSnapshot()
		providerIDs = s.Registry.ProviderIDs()
	}
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, observability.Snapshot(s.usageDir(), window, cooling, providerIDs, time.Now().UTC()))
}

// handleConsoleRequests mirrors GET /api/console/requests: the newest usage
// rows first with the pre-formatted UTC+8 stamp, plus the row count.
func (s *Server) handleConsoleRequests(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil {
			limit = parsed
		}
	}
	rows := observability.RecentRequests(s.usageDir(), limit)
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{
		"requests": rows,
		"count":    len(rows),
	})
}
