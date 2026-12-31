package httpd

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/accountadmin"
	"github.com/xincen0725/token-freedom/internal/core/egress"
	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/service"
)

// accountConsoleCtx resolves (provider, admin) after the legacy guards:
// loopback 403, nativeClientGuard (404/400), non-workbuddy -> 400 not-supported
// detail text (per legacy setter-getattr fallbacks).
type accountConsoleCtx struct {
	provider *providers.ProviderConfig
	admin    *service.WorkbuddyAccountAdmin
	egress   *egress.Pool
}

func (s *Server) workbuddyAccountConsole(w http.ResponseWriter, r *http.Request, unsupported string) (*accountConsoleCtx, string, map[string]any, bool) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return nil, "", nil, false
	}
	providerID := r.PathValue("provider_id")
	provider, ok := s.nativeClientGuard(w, providerID)
	if !ok {
		return nil, "", nil, false
	}
	payload := map[string]any{}
	if r.Body != nil {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 2<<20))
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &payload); err != nil {
				writeErr(w, http.StatusBadRequest, "请求体必须是 JSON", "invalid_request_error", "invalid_request")
				return nil, "", nil, false
			}
		}
	}
	accountID := ""
	if value, ok := payload["account_id"].(string); ok {
		accountID = strings.TrimSpace(value)
	}
	if accountID == "" {
		writeErr(w, http.StatusBadRequest, "account_id is required", "invalid_request_error", "invalid_request")
		return nil, "", nil, false
	}
	if provider.Kind != "workbuddy-native" {
		if unsupported != "" {
			writeErr(w, http.StatusBadRequest, unsupported, "invalid_request_error", "invalid_request")
			return nil, "", nil, false
		}
		writeErr(w, http.StatusServiceUnavailable, "provider client is not ready", "server_error", "unavailable")
		return nil, "", nil, false
	}
	if s.Registry == nil {
		writeErr(w, http.StatusServiceUnavailable, "provider client is not ready", "server_error", "unavailable")
		return nil, "", nil, false
	}
	admin := s.Registry.WorkbuddyAccountAdmin(providerID)
	egressPool, _, _ := egress.BuildPool(s.Config.ProvidersFile, joinPath(s.Registry.StateDir, "egress_slots.json"))
	return &accountConsoleCtx{provider: provider, admin: admin, egress: egressPool}, accountID, payload, true
}

func writeAccountConsoleResult(w http.ResponseWriter, result map[string]any, err error) {
	if err == nil {
		w.Header().Set("Content-Type", "application/json")
		writeJSON(w, result)
		return
	}
	var fileErr *accountadmin.AccountFileError
	if errors.As(err, &fileErr) {
		writeHTTPException(w, http.StatusBadRequest, fileErr.Message)
		return
	}
	var noCap *service.NoCapacityError
	if errors.As(err, &noCap) {
		// legacy _find raises NoCapacity (ApiError 503 no_capacity), escaping to global handler
		writeErr(w, http.StatusServiceUnavailable, noCap.Message, "server_error", "no_capacity")
		return
	}
	var badReserve *service.AccountReserveBadRequest
	if errors.As(err, &badReserve) {
		writeHTTPException(w, http.StatusBadRequest, badReserve.Message)
		return
	}
	var refusal *service.RefusalError
	if errors.As(err, &refusal) {
		// legacy routes except AccountFileError -> UpstreamError (ApiError) bubbles
		// to the global ApiError handler: OpenAI envelope with exc.status_code.
		writeErr(w, refusal.Status, refusal.Message, refusal.Type, refusal.Code)
		return
	}
	writeHTTPException(w, http.StatusInternalServerError, err.Error())
}

func writeHTTPException(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	writeJSON(w, map[string]any{"detail": detail})
}

func (s *Server) handleAccountEnabled(w http.ResponseWriter, r *http.Request) {
	ctx, accountID, payload, ok := s.workbuddyAccountConsole(w, r, "")
	if !ok {
		return
	}
	res, err := ctx.admin.SetEnabled(accountID, truthyJS(payload["enabled"]))
	writeAccountConsoleResult(w, res, err)
}

func (s *Server) handleAccountLabel(w http.ResponseWriter, r *http.Request) {
	providerID := r.PathValue("provider_id")
	ctx, accountID, payload, ok := s.workbuddyAccountConsole(w, r, providerID+" does not support renaming accounts")
	if !ok {
		return
	}
	res, err := ctx.admin.SetLabel(accountID, pyLabelStr(payload["label"]))
	writeAccountConsoleResult(w, res, err)
}

func (s *Server) handleAccountReserve(w http.ResponseWriter, r *http.Request) {
	providerID := r.PathValue("provider_id")
	ctx, accountID, payload, ok := s.workbuddyAccountConsole(w, r, providerID+" does not support per-account reserve")
	if !ok {
		return
	}
	raw := payload["reserve_credits_override"]
	res, err := ctx.admin.SetReserve(accountID, raw)
	writeAccountConsoleResult(w, res, err)
}

func (s *Server) handleAccountEgress(w http.ResponseWriter, r *http.Request) {
	providerID := r.PathValue("provider_id")
	ctx, accountID, payload, ok := s.workbuddyAccountConsole(w, r, providerID+" 不支持在控制台改出口槽")
	if !ok {
		return
	}
	res, err := ctx.admin.SetEgress(accountID, pyLabelStr(payload["egress_id"]), ctx.egress)
	if err != nil {
		// legacy egress route maps ApiError to HTTPException(400)
		var refusal *service.RefusalError
		if errors.As(err, &refusal) {
			writeHTTPException(w, http.StatusBadRequest, refusal.Message)
			return
		}
	}
	writeAccountConsoleResult(w, res, err)
}

func (s *Server) handleAccountTrash(w http.ResponseWriter, r *http.Request) {
	providerID := r.PathValue("provider_id")
	ctx, accountID, _, ok := s.workbuddyAccountConsole(w, r, providerID+" 暂不支持在控制台删除账号")
	if !ok {
		return
	}
	res, err := ctx.admin.Trash(accountID)
	if err != nil {
		var fileErr *accountadmin.AccountFileError
		if errors.As(err, &fileErr) {
			writeHTTPException(w, http.StatusBadRequest, fileErr.Message)
			return
		}
		var noCap *service.NoCapacityError
		if errors.As(err, &noCap) {
			writeHTTPException(w, http.StatusServiceUnavailable, noCap.Message)
			return
		}
	}
	writeAccountConsoleResult(w, res, err)
}

func (s *Server) handleAccountRefresh(w http.ResponseWriter, r *http.Request) {
	providerID := r.PathValue("provider_id")
	ctx, accountID, _, ok := s.workbuddyAccountConsole(w, r, providerID+" does not support manual refresh")
	if !ok {
		return
	}
	res, err := ctx.admin.Refresh(accountID)
	if err != nil {
		var fileErr *accountadmin.AccountFileError
		if errors.As(err, &fileErr) {
			writeHTTPException(w, http.StatusBadRequest, fileErr.Message)
			return
		}
		writeHTTPException(w, http.StatusBadGateway, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, res)
}

func (s *Server) handleAccountReload(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	providerID := r.PathValue("provider_id")
	provider, ok := s.nativeClientGuard(w, providerID)
	if !ok {
		return
	}
	if provider.Kind != "workbuddy-native" || s.Registry == nil {
		writeHTTPException(w, http.StatusServiceUnavailable, "provider client is not ready")
		return
	}
	admin := s.Registry.WorkbuddyAccountAdmin(providerID)
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, admin.ReloadAccounts())
}

func truthyJS(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0
	case int:
		return typed != 0
	}
	return true
}

func pyLabelStr(value any) string {
	if value == nil {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}
	switch typed := value.(type) {
	case bool:
		if typed {
			return "True"
		}
		return "False"
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	}
	return ""
}
