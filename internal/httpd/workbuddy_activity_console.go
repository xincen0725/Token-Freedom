package httpd

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/core/providers"
)

// nativeKinds mirrors legacy providers/models.py NATIVE_KINDS.
var nativeKinds = map[string]bool{
	"trae-native": true, "orca-native": true, "qoder-native": true,
	"zcode-native": true, "workbuddy-native": true, "kiro-native": true,
	"minimax-native": true, "grok-native": true, "codearts-native": true,
	"vibe-native": true, "chatgpt-native": true,
}

func (s *Server) consoleProvider(providerID string) *providers.ProviderConfig {
	if s.Registry == nil {
		return nil
	}
	for index := range s.Registry.Config {
		if s.Registry.Config[index].ID == providerID {
			return &s.Registry.Config[index]
		}
	}
	return nil
}

// nativeClientGuard mirrors legacy _native_client's two refusals (unknown
// provider 404, sidecar provider 400 sidecar 账号由其网关管理).
func (s *Server) nativeClientGuard(w http.ResponseWriter, providerID string) (*providers.ProviderConfig, bool) {
	provider := s.consoleProvider(providerID)
	if provider == nil {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("unknown provider %q", providerID), "invalid_request_error", "not_found")
		return nil, false
	}
	if !nativeKinds[provider.Kind] {
		writeErr(w, http.StatusBadRequest, "sidecar 账号由其网关管理，控制台只读", "invalid_request_error", "invalid_request")
		return nil, false
	}
	return provider, true
}

// handleAccountActivity mirrors legacy console_account_activity
// (GET /api/console/accounts/{provider_id}/activity): query range (default 7d),
// account, task, result, limit (default 200); answers rows/count/total/provider_id.
func (s *Server) handleAccountActivity(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	query := r.URL.Query()
	rangeKey := query.Get("range")
	if rangeKey == "" {
		rangeKey = "7d"
	}
	limit := 200
	if raw := query.Get("limit"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil {
			limit = parsed
		}
	}
	path := workbuddy.ActivityLogPath(workbuddy.AccountsDir())
	rows, total := workbuddy.ActivityRows(path, rangeKey, query.Get("account"), query.Get("task"), query.Get("result"), limit, float64(time.Now().Unix()))
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{
		"rows":        rows,
		"count":       len(rows),
		"total":       total,
		"provider_id": r.PathValue("provider_id"),
	})
}

// handleAccountTest mirrors legacy console_account_test
// (POST /api/console/accounts/{provider_id}/test): account_id required (400);
// model from payload or settings.workbuddy_test_model for workbuddy; answers
// the probe result plus provider_cooling. Never 500 on probe failure (502 for
// unexpected crashes).
func (s *Server) handleAccountTest(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	providerID := r.PathValue("provider_id")
	provider, ok := s.nativeClientGuard(w, providerID)
	if !ok {
		return
	}
	payload := map[string]any{}
	if r.Body != nil {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &payload); err != nil {
				writeErr(w, http.StatusBadRequest, "invalid JSON payload", "invalid_request_error", "invalid_request")
				return
			}
		}
	}
	accountID := ""
	if value, ok := payload["account_id"].(string); ok {
		accountID = trimSpace(value)
	}
	if accountID == "" {
		writeErr(w, http.StatusBadRequest, "account_id is required", "invalid_request_error", "invalid_request")
		return
	}
	model := ""
	if value, ok := payload["model"].(string); ok {
		model = value
	}
	if provider.Kind != "workbuddy-native" {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("%s 暂不支持控制台测试", provider.Kind), "invalid_request_error", "not_implemented")
		return
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			writeErr(w, http.StatusBadGateway, fmt.Sprint(recovered), "upstream_error", "probe_failed")
		}
	}()
	result := s.Registry.TestWorkbuddyAccount(providerID, accountID, model)
	cooling := false
	if s.Registry != nil && s.Registry.Cooldowns != nil {
		cooling = s.Registry.Cooldowns.IsCooling(providerID, model, nil)
	}
	result["provider_cooling"] = cooling
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, result)
}

func trimSpace(text string) string {
	start, end := 0, len(text)
	for start < end {
		switch text[start] {
		case ' ', '\t', '\n', '\r':
			start++
		default:
			goto right
		}
	}
right:
	for end > start {
		switch text[end-1] {
		case ' ', '\t', '\n', '\r':
			end--
		default:
			return text[start:end]
		}
	}
	return text[start:end]
}
