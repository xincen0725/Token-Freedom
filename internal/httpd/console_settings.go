package httpd

import (
	"github.com/xincen0725/token-freedom/internal/core/apikeys"
	"github.com/xincen0725/token-freedom/internal/core/guards"
	"net/http"
	"os"
	"path/filepath"
)

// handleRoot mirrors legacy app.root (GET /): the tiny discovery document at
// the gateway root. The exact "/{$}" mux pattern keeps this from swallowing
// unknown GET paths.
func (s *Server) handleRoot(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{
		"name":    "apihub",
		"version": "0.1.0",
		"docs":    "/docs",
	})
}

// consoleConfigured reports whether this server carries enough configured
// state for the lazy console stores. A bare Server{} answers the legacy
// "not initialised" 503s instead of writing into the checkout.
func (s *Server) consoleConfigured() bool {
	return s.Settings != nil || s.Registry != nil ||
		s.Config.StateDir != "" || s.Config.APIKeysFile != ""
}

// consoleDataPath resolves a console data file: the configured state dir, the
// registry's state dir when main wired one separately, then legacy data/.
func (s *Server) consoleDataPath(name string) string {
	if s.Config.StateDir != "" {
		return filepath.Join(s.Config.StateDir, name)
	}
	if s.Registry != nil && s.Registry.StateDir != "" {
		return filepath.Join(s.Registry.StateDir, name)
	}
	return filepath.Join("data", name)
}

// consoleKeyStore returns the shared runtime key store (legacy
// app.state.api_keys = KeyStore(data_dir / "api_keys.json")), lazily built.
func (s *Server) consoleKeyStore() *apikeys.KeyStore {
	s.storesMu.Lock()
	defer s.storesMu.Unlock()
	if s.APIKeyStore != nil {
		return s.APIKeyStore
	}
	if !s.consoleConfigured() {
		return nil
	}
	path := s.Config.APIKeysFile
	if path == "" {
		path = s.consoleDataPath("api_keys.json")
	}
	s.APIKeyStore = apikeys.NewKeyStore(path)
	return s.APIKeyStore
}

// accountLimitsStore returns the shared guard table (legacy
// app.state.account_limits), preferring the registry's instance so a saved
// console edit reaches every pool without a restart.
func (s *Server) accountLimitsStore() *guards.AccountLimits {
	s.storesMu.Lock()
	defer s.storesMu.Unlock()
	if s.AccountLimits != nil {
		return s.AccountLimits
	}
	if !s.consoleConfigured() {
		return nil
	}
	if s.Registry != nil && s.Registry.AccountLimits != nil {
		s.AccountLimits = s.Registry.AccountLimits
		return s.AccountLimits
	}
	s.AccountLimits = guards.NewAccountLimits(s.consoleDataPath("account_limits.json"))
	return s.AccountLimits
}

// handleConsoleSettings mirrors legacy console_settings (GET
// /api/console/settings): everything the settings page shows in one call.
func (s *Server) handleConsoleSettings(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	host := s.Config.ServerHost
	if host == "" {
		host = "127.0.0.1"
	}
	port := s.Config.ServerPort
	if port <= 0 {
		port = 8800
	}
	logLevel := s.Config.LogLevel
	if logLevel == "" {
		logLevel = "INFO"
	}
	idleTimeout := s.Config.UpstreamIdleTimeoutSeconds
	if idleTimeout <= 0 {
		idleTimeout = 120.0
	}
	requireAPIKey := true
	if s.Config.RequireAPIKey != nil {
		requireAPIKey = *s.Config.RequireAPIKey
	}
	allowedIPs := []string{"127.0.0.1", "::1"}
	if s.Config.AllowedIPs != nil {
		allowedIPs = append([]string{}, s.Config.AllowedIPs...)
	}
	keys := []map[string]any{}
	if store := s.consoleKeyStore(); store != nil {
		for _, key := range store.List() {
			keys = append(keys, key.ToDict(false))
		}
	}
	runtime := map[string]any{}
	if s.Settings != nil {
		runtime = s.Settings.View()
	}
	accountLimits := map[string]any{}
	if store := s.accountLimitsStore(); store != nil {
		accountLimits = store.ToDict()
	}
	providers := []map[string]any{}
	if s.Registry != nil {
		for _, provider := range s.Registry.Config {
			models := []string{}
			for _, model := range provider.Models {
				if model == "*" {
					continue
				}
				// Legacy config._providers drops kiro's unroutable picker id
				// before ProviderConfig sees it, so settings never offers it.
				if provider.Platform == "kiro" && model == "auto" {
					continue
				}
				models = append(models, model)
			}
			platformEnabled := true
			if s.Settings != nil {
				platformEnabled = s.Settings.IsPlatformEnabled(provider.Platform)
			}
			origin := provider.Origin
			if origin == "" {
				origin = "config"
			}
			providers = append(providers, map[string]any{
				"id":               provider.ID,
				"platform":         provider.Platform,
				"realm":            provider.Realm,
				"models":           models,
				"balance_unit":     s.platformBalanceUnit(provider.Platform),
				"platform_enabled": platformEnabled,
				"enabled":          provider.Enabled,
				"origin":           origin,
			})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{
		"server": map[string]any{
			"host":                          host,
			"port":                          port,
			"log_level":                     logLevel,
			"mock_upstream":                 s.Config.MockUpstream,
			"upstream_idle_timeout_seconds": idleTimeout,
		},
		"security": map[string]any{
			"require_api_key":  requireAPIKey,
			"allowed_ips":      allowedIPs,
			"config_key_count": len(s.Config.APIKeys),
		},
		"keys":           keys,
		"runtime":        runtime,
		"account_limits": accountLimits,
		"providers":      providers,
	})
}

// platformBalanceUnit mirrors legacy _platform_balance_unit: read the unit
// last published into the guards quota store, "" when unknown. The settings
// page never triggers a fresh upstream call just to label a field.
func (s *Server) platformBalanceUnit(platform string) string {
	if platform == "" {
		return ""
	}
	return guards.ReadQuotaUnit(s.quotaUnitsPath(), platform)
}

func (s *Server) quotaUnitsPath() string {
	if s.Config.StateDir != "" {
		return filepath.Join(s.Config.StateDir, "guards.json")
	}
	if s.Registry != nil && s.Registry.StateDir != "" {
		return filepath.Join(s.Registry.StateDir, "guards.json")
	}
	if dir := os.Getenv("APIHUB_STATE_DIR"); dir != "" {
		return filepath.Join(dir, "guards.json")
	}
	if dir := os.Getenv("APIHUB_DATA_DIR"); dir != "" {
		return filepath.Join(dir, "state", "guards.json")
	}
	return ""
}

// handleConsoleLimitsUpdate mirrors legacy console_limits_update
// (POST /api/console/settings/limits): save the account-guard table patch.
func (s *Server) handleConsoleLimitsUpdate(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	store := s.accountLimitsStore()
	if store == nil {
		writeHTTPException(w, http.StatusServiceUnavailable, "限额配置未初始化")
		return
	}
	payload, ok := readJSONObjectBody(w, r)
	if !ok {
		return
	}
	var limits map[string]any
	if raw, present := payload["limits"]; present && raw != nil {
		typed, isObject := raw.(map[string]any)
		if !isObject {
			writeHTTPException(w, http.StatusBadRequest, "limits 必须是对象")
			return
		}
		limits = typed
	}
	var hours any
	if value, present := payload["credits_refresh_hours"]; present {
		hours = value
	}
	result := store.UpdateFromMap(limits, hours)
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{"account_limits": result})
}

// queryLast returns the last value of a repeated query parameter, matching
// Starlette's QueryParams lookup.
func queryLast(r *http.Request, name string) string {
	values := r.URL.Query()[name]
	if len(values) == 0 {
		return ""
	}
	return values[len(values)-1]
}
