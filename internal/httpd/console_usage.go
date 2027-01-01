package httpd

import (
	"net/http"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/observability"
	"github.com/xincen0725/token-freedom/internal/core/quotastats"
	"github.com/xincen0725/token-freedom/internal/core/usagestats"
)

// handleConsoleUsage mirrors legacy console_usage (GET /api/console/usage):
// aggregated usage for one window — cards, series, per-model/per-account
// tables, credit rows, heatmap and percentiles from the ledger rows — plus the
// remaining-quota block computed from the same rows and the live workbuddy
// account pool. `range` is a plain query string; anything outside the legacy
// keys falls back to "today" inside the builders.
func (s *Server) handleConsoleUsage(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	rangeKey := queryLast(r, "range")
	rows := observability.LoadRows(s.usageDir(), nil)
	payload := usagestats.BuildUsage(rows, rangeKey, time.Now())
	var accounts []quotastats.Account
	if s.Registry != nil {
		accounts = s.Registry.WorkbuddyQuotaAccounts()
	}
	// free_models is the legacy _free_workbuddy_models() hook (the most recent
	// upstream catalogue cache). Go has no workbuddy catalogue cache yet, so
	// nil lets build_quota use its REPORTED_MODELS whitelist fallback.
	payload["quota"] = quotastats.BuildQuota(rows, accounts, "workbuddy", 0, nil)
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, payload)
}
