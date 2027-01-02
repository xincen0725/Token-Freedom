// Package httpd wires the request router and the three P1 endpoints:
// /health, /v1/models and /debug/echo (debug-only, outside the frozen
// contract). x-request-id follows the frozen contract §3.3: echo the
// client header when present, otherwise mint 32 lowercase hex chars.
package httpd

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/apikeys"
	"github.com/xincen0725/token-freedom/internal/core/compactionreport"
	"github.com/xincen0725/token-freedom/internal/core/guards"
	"github.com/xincen0725/token-freedom/internal/core/logbuffer"
	coreprotocol "github.com/xincen0725/token-freedom/internal/core/protocol"
	"github.com/xincen0725/token-freedom/internal/core/render"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
	"github.com/xincen0725/token-freedom/internal/modelcatalog"
	"github.com/xincen0725/token-freedom/internal/protocol"
	"github.com/xincen0725/token-freedom/internal/service"
	"github.com/xincen0725/token-freedom/internal/web/assembly"
)

type Config struct {
	ModelsDir string
	// SettingsFile is the runtime-switch document path; empty disables the
	// settings endpoint (503, mirroring the legacy "not initialised").
	SettingsFile string
	// WebDir is the P3 console source root (web/); empty disables /console.
	WebDir string
	// LegacyBase is the legacy gateway origin for the P4-a passthrough
	// shell (e.g. http://127.0.0.1:8800). Empty disables the /v1
	// passthrough route: the shell must be switched on explicitly.
	LegacyBase string
	// APIKeys are the credentials the shell itself accepts (legacy
	// require_api_key parity). Empty keeps the pass-through behaviour:
	// the legacy gateway verifies the token it was forwarded. Non-empty
	// turns the shell into the verifier: a bad token never reaches the
	// legacy, and the envelope reads exactly what deps.py would answer.
	APIKeys []string
	// ProvidersFile, when set together with Backend "go", turns the
	// gateway into the direct sidecar forwarder (P4-c).
	ProvidersFile string
	// Backend selects the /v1/chat/completions engine: "go" routes via
	// the service registry; anything else is the legacy passthrough.
	Backend string
	// StateDir is the key-pool state directory for direct mode; empty
	// keeps pools memory-only.
	StateDir string
	// APIKeysFile overrides the console-minted key store path. Empty uses
	// <StateDir>/api_keys.json, falling back to legacy data/api_keys.json
	// when no state directory is configured.
	APIKeysFile string
	// Server and security fields reported by GET /api/console/settings
	// (legacy ServerConfig / SecurityConfig). Zero values fall back to the
	// legacy defaults (127.0.0.1:8800, INFO, 120 s idle, require_api_key
	// true, allowed_ips 127.0.0.1/::1).
	ServerHost                 string
	ServerPort                 int
	LogLevel                   string
	MockUpstream               bool
	UpstreamIdleTimeoutSeconds float64
	RequireAPIKey              *bool
	AllowedIPs                 []string
}

// maxPassThroughBody bounds the validated request the shell forwards; the
// legacy server.max_body_bytes default. The buffered shell exists so the
// old gateway stays the only production truth; the direct sidecar mode
// (P4-c) replaces it with streaming.
const maxPassThroughBody = 4 << 20 // bytes

// Server assembles the stdlib mux with method-aware route patterns
// (Go 1.22+), then layers request-id and access-log middlewares on top.
type Server struct {
	Config Config
	// Settings is loaded once at handler construction; the wiring layer
	// owns the shared instance in the long-running process.
	Settings *runtimesettings.Settings
	// Console assembles the P3 page when WebDir is set.
	Console *consoleweb.Assembler
	// Legacy is the transport the passthrough shell forwards through.
	Legacy Transport
	// Registry is the direct-mode provider registry (P4-c); nil until
	// main wires it from the providers file.
	Registry *service.Registry
	// APIKeyStore overrides the lazy console-minted key store (tests).
	APIKeyStore *apikeys.KeyStore
	// AccountLimits overrides the shared guard table (tests); otherwise the
	// registry's shared instance or the state-dir file is used.
	AccountLimits *guards.AccountLimits
	// Logs is the console log ring; nil reads the process-wide logbuffer.Default.
	Logs *logbuffer.Ring
	// storesMu guards lazy console store construction.
	storesMu sync.Mutex
	// egressMu guards the lazily built console egress pool; egressState is
	// the process-lifetime pool + runtime-slot store (legacy
	// app.state.egress / egress_slots), so expanded container children keep
	// their Parent until the process ends.
	egressMu    sync.Mutex
	egressState *egressConsoleCtx
}

// Transport is the HTTP seam used by the passthrough shell. The shape is
// identical to sidecar.HTTPTransport.Do so a shared instance serves both.
type Transport interface {
	Do(method, url string, headers map[string]string, body []byte) (*Response, error)
}

// Response is a complete buffered upstream answer.
type Response struct {
	StatusCode int
	Headers    map[string]string
	Body       []byte
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.handleRoot)
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("GET /v1/models", s.handleModels)
	mux.HandleFunc("GET /debug/echo", s.handleDebugEcho)
	mux.HandleFunc("GET /api/console/settings", s.handleConsoleSettings)
	mux.HandleFunc("POST /api/console/settings/limits", s.handleConsoleLimitsUpdate)
	mux.HandleFunc("POST /api/console/settings/runtime", s.handleRuntimeUpdate)
	mux.HandleFunc("GET /api/console/settings/runtime", s.handleRuntimeView)
	mux.HandleFunc("POST /api/console/keys", s.handleConsoleKeyCreate)
	mux.HandleFunc("DELETE /api/console/keys/{key_id}", s.handleConsoleKeyRevoke)
	mux.HandleFunc("GET /api/console/logs", s.handleConsoleLogs)
	mux.HandleFunc("GET /api/console/usage", s.handleConsoleUsage)
	mux.HandleFunc("GET /api/console/memory", s.handleConsoleMemoryState)
	mux.HandleFunc("POST /api/console/memory/archive", s.handleConsoleMemoryArchive)
	mux.HandleFunc("POST /api/console/memory/write", s.handleConsoleMemoryWrite)
	mux.HandleFunc("POST /api/console/egress/slots", s.handleConsoleEgressSlotSave)
	mux.HandleFunc("DELETE /api/console/egress/slots/{slot_id}", s.handleConsoleEgressSlotDelete)
	mux.HandleFunc("GET /api/console/tavily", s.handleConsoleTavily)
	mux.HandleFunc("POST /api/console/tavily/keys", s.handleConsoleTavilyAddKey)
	mux.HandleFunc("DELETE /api/console/tavily/keys", s.handleConsoleTavilyRemoveKey)
	mux.HandleFunc("POST /api/console/tavily/notes", s.handleConsoleTavilyNote)
	mux.HandleFunc("POST /api/console/platforms/{platform}/enabled", s.handlePlatformEnabled)
	mux.HandleFunc("GET /api/console/accounts/{provider_id}/activity", s.handleAccountActivity)
	mux.HandleFunc("POST /api/console/accounts/{provider_id}/test", s.handleAccountTest)
	mux.HandleFunc("POST /api/console/accounts/{provider_id}/enabled", s.handleAccountEnabled)
	mux.HandleFunc("POST /api/console/accounts/{provider_id}/label", s.handleAccountLabel)
	mux.HandleFunc("POST /api/console/accounts/{provider_id}/reserve", s.handleAccountReserve)
	mux.HandleFunc("POST /api/console/accounts/{provider_id}/egress", s.handleAccountEgress)
	mux.HandleFunc("POST /api/console/accounts/{provider_id}/trash", s.handleAccountTrash)
	mux.HandleFunc("POST /api/console/accounts/{provider_id}/refresh", s.handleAccountRefresh)
	mux.HandleFunc("POST /api/console/accounts/{provider_id}/reload", s.handleAccountReload)
	mux.HandleFunc("GET /api/console/metrics", s.handleConsoleMetrics)
	mux.HandleFunc("GET /api/console/requests", s.handleConsoleRequests)
	mux.HandleFunc("POST /v1/tools/agentic_search", s.handleAgenticSearchTool)
	mux.HandleFunc("POST /v1/tools/tavily_search", s.handleTavilySearchTool)
	mux.HandleFunc("GET /api/console/injection", s.handleInjectionGet)
	mux.HandleFunc("POST /api/console/injection/preview", s.handleInjectionPreview)
	mux.HandleFunc("POST /api/console/injection/save", s.handleInjectionSave)
	mux.HandleFunc("POST /api/console/injection/delete", s.handleInjectionDelete)
	if s.Console != nil {
		mux.HandleFunc("GET /console", s.handleConsole)
	}
	if s.Config.LegacyBase != "" || s.Config.ProvidersFile != "" {
		mux.HandleFunc("POST /v1/chat/completions", s.handleChatCompletions)
		mux.HandleFunc("POST /v1/messages", s.handleMessages)
		mux.HandleFunc("POST /v1/responses", s.handleResponses)
	}
	return s.withRequestID(s.withAccessLog(mux))
}

// handleChatCompletions picks the engine: direct sidecar (Backend "go")
// when a provider file is loaded, otherwise the legacy passthrough.
func (s *Server) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	if s.Config.Backend == "go" && s.Config.ProvidersFile != "" && s.Registry != nil {
		s.handleChatCompletionsDirect(w, r)
		return
	}
	s.handleChatCompletionsLegacy(w, r)
}

// handleChatCompletionsLegacy is the P4-a passthrough shell: validate the
// request with the Go protocol parser (translation bugs pinned by diff
// tests), then forward the *verbatim* body to the still-running legacy
// gateway and stream the answer back unchanged. The old gateway remains the
// only production truth; every byte of the reply is its reply.
func (s *Server) handleChatCompletionsLegacy(w http.ResponseWriter, r *http.Request) {
	if !s.authorize(w, r) {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxPassThroughBody+1))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "request body unreadable", "invalid_request_error", "invalid_request")
		return
	}
	if len(raw) > maxPassThroughBody {
		writeErr(w, http.StatusRequestEntityTooLarge,
			fmt.Sprintf("request body exceeds %d bytes", maxPassThroughBody),
			"invalid_request_error", "payload_too_large")
		return
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		writeErr(w, http.StatusBadRequest, "request body must be valid JSON",
			"invalid_request_error", "invalid_request")
		return
	}
	if _, err := coreprotocol.ParseChatRequest(data, coreprotocol.SessionKeyFromHeaders(headerMap(r.Header))); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error(),
			"invalid_request_error", "invalid_request")
		return
	}

	url := strings.TrimRight(s.Config.LegacyBase, "/") + "/v1/chat/completions"
	headers := map[string]string{
		"content-type": r.Header.Get("Content-Type"),
	}
	if value := r.Header.Get("Authorization"); value != "" {
		headers["authorization"] = value
	}
	if value := r.Header.Get("X-Request-Id"); value != "" {
		headers["x-request-id"] = value
	}
	transport := s.Legacy
	response, transportErr := transport.Do("POST", url, headers, raw)
	if transportErr != nil {
		log.Printf("legacy passthrough %s: %v", url, transportErr)
		writeErr(w, http.StatusBadGateway, "legacy gateway unreachable",
			"upstream_error", "upstream_error")
		return
	}
	w.Header().Set("Content-Type", firstNonEmpty(response.Headers["content-type"], response.Headers["Content-Type"], "text/event-stream"))
	if value := firstNonEmpty(response.Headers["x-request-id"], response.Headers["X-Request-Id"]); value != "" {
		w.Header().Set("x-request-id", value)
	}
	w.WriteHeader(response.StatusCode)
	_, _ = w.Write(response.Body)
}

// handleChatCompletionsDirect is the P4-c direct sidecar engine: the same
// canonical parse the shell runs, then one client stream resolved by the
// provider registry, rendered token by token with the writer the buffered
// renderer shares. The legacy gateway is not consulted at all.
func (s *Server) handleChatCompletionsDirect(w http.ResponseWriter, r *http.Request) {
	if !s.authorize(w, r) {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxPassThroughBody+1))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "request body unreadable", "invalid_request_error", "invalid_request")
		return
	}
	if len(raw) > maxPassThroughBody {
		writeErr(w, http.StatusRequestEntityTooLarge,
			fmt.Sprintf("request body exceeds %d bytes", maxPassThroughBody),
			"invalid_request_error", "payload_too_large")
		return
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		writeErr(w, http.StatusBadRequest, "request body must be valid JSON",
			"invalid_request_error", "invalid_request")
		return
	}
	model := ""
	if text, ok := data["model"].(string); ok {
		model = text
	}
	parsed, err := service.ParseChat(data, headerMap(r.Header))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error(), "invalid_request_error", "invalid_request")
		return
	}
	if s.Registry.StreamRequired(parsed) {
		writeErr(w, http.StatusBadRequest, service.StreamRequiredMessage, "invalid_request_error", "stream_required")
		return
	}

	flusher, _ := w.(http.Flusher)
	report := &compactionreport.State{}
	started := false
	start := func() {
		if started {
			return
		}
		started = true
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")
		// The header is only decided once the first frame exists: compaction
		// happens inside the first forward step, exactly like legacy
		// _prefetch_first pulls one event before writing headers.
		if value := report.HeaderValue(); value != "" {
			w.Header().Set(compactionreport.HeaderName, value)
		}
		w.WriteHeader(http.StatusOK)
	}

	// Resolution and the provider cooldown gate answer real HTTP statuses
	// before the stream commits (legacy _resolve_runtime raises before
	// StreamingResponse is built): 400 model_not_served / 503 provider_disabled
	// / 501 not_implemented / 429 provider_cooling / 503 no_capacity.
	if refusal := s.Registry.Preflight(model); refusal != nil {
		if refusal.RetryAfter != nil {
			w.Header().Set("Retry-After", fmt.Sprintf("%d", int(mathCeil(*refusal.RetryAfter))))
		}
		writeErr(w, refusal.Status, refusal.Message, refusal.Type, refusal.Code)
		return
	}

	if !parsed.Stream {
		s.serveBuffered(w, parsed, model, report, service.ProtocolChat, s.keyIDFor(r))
		return
	}
	out := func(frame string) error {
		start()
		return writeSSE(w, flusher, frame)
	}
	status, upstreamErr := s.Registry.ForwardWithOptions(parsed, model, out, report, service.ProtocolChat, true, s.keyIDFor(r))
	if upstreamErr != nil {
		var refusal *service.RefusalError
		if errors.As(upstreamErr, &refusal) {
			if refusal.RetryAfter != nil {
				w.Header().Set("Retry-After", fmt.Sprintf("%d", int(mathCeil(*refusal.RetryAfter))))
			}
			if !started {
				writeErr(w, refusal.Status, refusal.Message, refusal.Type, refusal.Code)
				return
			}
		}
		// The route pipeline held every byte back until a real event, so
		// reaching here without started means nothing was written: answer
		// the classified HTTP error exactly like legacy's handler after
		// _raise_if_failed_before_stream (api_error_for_event: status/type
		// from the event code table, code/message preserved; no upstream
		// Retry-After is carried over).
		log.Printf("direct chat %s: %v", model, upstreamErr)
		if !started {
			presented := service.PresentError(upstreamErr)
			writeErr(w, presented.Status, presented.Message, presented.Type, presented.Code)
			return
		}
		// Output already started (fallback for an error raised after the
		// sink wrote frames): keep HTTP 200 and close with the legacy
		// in-band error frame carrying the error object's own code/message
		// and only the retryable flag the adapter attached.
		_ = writeSSE(w, flusher, render.ErrorEventFrame(
			service.TypedErrorCode(upstreamErr), service.TypedErrorMessage(upstreamErr), service.AttachedRetryable(upstreamErr)))
		return
	}
	_ = status
	start()
}

// mathCeil rounds a Retry-After second count up, never below one: a
// Retry-After: 0 reads as "retry now", the hammering the header exists to
// stop (legacy PoolBusy retry_after rounding).
func mathCeil(seconds float64) int {
	wait := int(math.Ceil(seconds))
	if wait < 1 {
		return 1
	}
	return wait
}

func writeSSE(w http.ResponseWriter, flusher http.Flusher, frame string) error {
	if frame == "" {
		return nil
	}
	if _, err := w.Write([]byte(frame)); err != nil {
		return err
	}
	if flusher != nil {
		flusher.Flush()
	}
	return nil
}

// handleConsole serves the assembled page, loopback-only like the legacy
// /console route.
func (s *Server) handleConsole(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	page, err := s.Console.Page()
	if err != nil {
		log.Printf("console page unavailable: %v", err)
		writeErr(w, http.StatusServiceUnavailable, "控制台页面不可用", "server_error", "console_page_missing")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(page))
}

// handleRuntimeView replies with the current switch document, loopback-only.
func (s *Server) handleRuntimeView(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	if s.Settings == nil {
		writeErr(w, http.StatusServiceUnavailable, "运行时设置未初始化", "server_error", "settings_unavailable")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{
		"ok":      true,
		"runtime": s.Settings.View(),
	})
}

// handleRuntimeUpdate is legacy console_runtime_update
// (POST /api/console/settings/runtime): body (dict) and 21 typed query params
// merge, query wins over body, absent/empty query omitted. FastAPI types bool
// params as bool ("true"/"false"/"1"/"0" -> bool, non-boolean string -> 422)
// and int params as int (non-integer string -> 422); str params stay strings.
func (s *Server) handleRuntimeUpdate(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	if s.Settings == nil {
		writeErr(w, http.StatusServiceUnavailable, "运行时设置未初始化", "server_error", "settings_unavailable")
		return
	}
	payload := map[string]any{}
	if r.Body != nil {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if len(trimSpaceBytes(raw)) > 0 {
			_ = json.Unmarshal(raw, &payload)
		}
	}
	// FastAPI annotation types for named query params (routes.py:2143-2166).
	boolKeys := map[string]bool{
		"require_stream": true, "search_prefetch_enabled": true,
		"context_compress_enabled": true, "tool_output_compress_enabled": true,
		"tool_output_archive_enabled": true, "agent_rules_enabled": true,
		"memory_prompt_enabled": true, "daily_activity_enabled": true,
	}
	intKeys := map[string]bool{
		"context_compress_trigger_percent": true, "image_retain_rounds": true,
		"daily_activity_hour": true, "commit_guard_continuations": true,
		"loop_guard_repeat": true, "loop_guard_window": true,
	}
	known := map[string]bool{}
	for _, key := range []string{
		"require_stream", "search_prefetch_enabled",
		"context_compress_enabled", "context_compress_mode",
		"context_compress_trigger_percent",
		"tool_output_compress_enabled", "tool_output_archive_enabled",
		"image_retain_rounds", "tools_name_case",
		"daily_activity_model", "workbuddy_test_model",
		"daily_activity_enabled", "daily_activity_hour",
		"system_prompt", "prompt_mode",
		"agent_rules_enabled", "agent_rules_platforms",
		"memory_prompt_enabled", "memory_prompt_platforms",
		"memory_project_root", "memory_system_file",
		"commit_guard_continuations", "loop_guard_repeat", "loop_guard_window",
	} {
		known[key] = true
	}
	query := r.URL.Query()
	merged := map[string]any{}
	for key, value := range payload {
		if known[key] {
			merged[key] = value
		}
	}
	for key := range known {
		values, present := query[key]
		if !present || len(values) == 0 {
			continue
		}
		raw := values[len(values)-1]
		if boolKeys[key] {
			switch lowerStringASCII(raw) {
			case "true", "1", "yes", "on":
				merged[key] = true
			case "false", "0", "no", "off":
				merged[key] = false
			default:
				writeErr(w, http.StatusUnprocessableEntity, "Input should be a valid boolean, unable to interpret input", "validation_error", "unprocessable_entity")
				return
			}
			continue
		}
		if intKeys[key] {
			parsed, ok := parseIntStrict(raw)
			if !ok {
				writeErr(w, http.StatusUnprocessableEntity, "Input should be a valid integer, unable to parse string as an integer", "validation_error", "unprocessable_entity")
				return
			}
			merged[key] = parsed
			continue
		}
		merged[key] = raw
	}
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{
		"ok":      true,
		"runtime": s.Settings.UpdateFrom(merged),
	})
}

func trimSpaceBytes(raw []byte) []byte {
	start := 0
	for start < len(raw) && (raw[start] == ' ' || raw[start] == '\n' || raw[start] == '\r' || raw[start] == '\t') {
		start++
	}
	return raw[start:]
}

func lowerStringASCII(text string) string {
	out := make([]byte, len(text))
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		out[i] = c
	}
	return string(out)
}

func parseIntStrict(text string) (int, bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0, false
	}
	value := 0
	sign := 1
	index := 0
	if text[0] == '+' || text[0] == '-' {
		if text[0] == '-' {
			sign = -1
		}
		index = 1
	}
	if index >= len(text) {
		return 0, false
	}
	for ; index < len(text); index++ {
		if text[index] < '0' || text[index] > '9' {
			return 0, false
		}
		value = value*10 + int(text[index]-'0')
	}
	return sign * value, true
}

// handlePlatformEnabled mirrors POST /api/console/platforms/{platform}/enabled:
// the operator's whole-platform switch, addressed by platform (not provider id,
// a platform may own several providers). Off means the platform is gone from
// the gateway at once: /v1/models drops its rows and resolution answers
// platform_disabled; on restores both without a restart. The name must exist in
// the provider config (legacy validates against the deployment contract) so a
// typo is a 404, not a stored phantom. Go keeps no runtime provider store and
// no cache, so the legacy provider flip / catalog.invalidate have no
// counterpart and providers / native_started stay empty.
func (s *Server) handlePlatformEnabled(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	if s.Settings == nil {
		writeErr(w, http.StatusServiceUnavailable, "运行时设置未初始化", "server_error", "settings_unavailable")
		return
	}
	name := strings.TrimSpace(r.PathValue("platform"))
	if name == "" {
		writeErr(w, http.StatusBadRequest, "platform 不能为空", "invalid_request_error", "invalid_request")
		return
	}
	if s.Registry != nil && !s.knownPlatform(name) {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("未知平台 '%s'", name),
			"invalid_request_error", "unknown_platform")
		return
	}
	payload := map[string]any{}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&payload)
	}
	enabled := true
	if value, found := payload["enabled"]; found {
		enabled = pythonTruthy(value)
	}
	runtime := s.Settings.SetPlatformEnabled(name, enabled)
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{
		"ok":             true,
		"platform":       name,
		"enabled":        enabled,
		"runtime":        runtime,
		"providers":      []string{},
		"native_started": []string{},
	})
}

// knownPlatform reports whether the provider config names the platform at all
// (legacy ProviderRegistry.is_known_platform over all(), enabled or not).
func (s *Server) knownPlatform(name string) bool {
	for _, provider := range s.Registry.Config {
		if strings.TrimSpace(provider.Platform) == name {
			return true
		}
	}
	return false
}

// pythonTruthy mirrors Python bool(value) for the decoded JSON values the
// console payload carries (legacy payload.get("enabled", True)).
func pythonTruthy(value any) bool {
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
	case []any:
		return len(typed) > 0
	case map[string]any:
		return len(typed) > 0
	}
	return true
}

// isLoopback mirrors the legacy console guard.
func isLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return host == "testclient" || host == "localhost"
}

// headerMap lowers request headers into the map shape the parser reads.
func headerMap(header http.Header) map[string]string {
	out := map[string]string{}
	for name, values := range header {
		if len(values) > 0 {
			out[strings.ToLower(name)] = values[0]
		}
	}
	return out
}

// firstNonEmpty returns the first non-empty of the candidates (the
// transport stores canonicalised header keys, callers pass both casings).
func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// P1 health subset: four keys only. The remaining frozen keys
// (keepalive/checkin/providers/cooling/cooling_reasons/time) arrive
// with the modules that own them (P1.1.2 of the stage volume).
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{
		"status":        "ok",
		"version":       version,
		"db":            "not_connected",
		"mock_upstream": "off",
	})
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	models, err := modelcatalog.Load(s.Config.ModelsDir)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable,
			"model catalog unavailable", "server_error", "model_catalog_failed")
		return
	}
	models = s.visibleModels(models)
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{"object": "list", "data": models})
}

// visibleModels drops the entries whose platform the operator switched off
// (legacy catalog._is_on -> platform_enabled): a disabled platform is gone
// from /v1/models immediately, not after a cache TTL. Entries carrying no
// platform-qualified owner prefix are always listed.
func (s *Server) visibleModels(models []any) []any {
	if s.Settings == nil {
		return models
	}
	out := make([]any, 0, len(models))
	for _, entry := range models {
		row, ok := entry.(map[string]any)
		if !ok {
			out = append(out, entry)
			continue
		}
		owner := ""
		for _, key := range []string{"platform", "owned_by"} {
			if text, ok := row[key].(string); ok && text != "" {
				owner = text
				break
			}
		}
		if id, ok := row["id"].(string); owner == "" && ok {
			if slash := strings.Index(id, "/"); slash > 0 {
				owner = id[:slash]
			}
		}
		if owner != "" && !s.Settings.IsPlatformEnabled(owner) {
			continue
		}
		out = append(out, entry)
	}
	return out
}

// Debug-only SSE echo, outside the frozen contract; never enters
// snapshot.yaml or contract.manifest.json.
func (s *Server) handleDebugEcho(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	body, _ := io.ReadAll(r.Body)
	payload := string(body)
	if payload == "" {
		payload = `{"echo":"ok","path":"/debug/echo"}`
	}
	w.Write([]byte(protocol.Frame(payload)))
	w.Write([]byte(protocol.Frame(`{"event":"done"}`)))
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *Server) withRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("x-request-id")
		if id == "" {
			id = newRequestID()
		}
		w.Header().Set("x-request-id", id)
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withAccessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		log.Printf("%s %s in %.2fs", r.Method, r.URL.Path, time.Since(start).Seconds())
	})
}

func newRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// /dev/urandom failure is unrecoverable anyway; keep the log
		// correlation field present rather than empty.
		return fmt.Sprintf("%032x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

func writeJSON(w http.ResponseWriter, v any) {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(true)
	// Encode failure leaves a header set but no body; the request-id
	// middleware already committed at least one header write attempt,
	// so there is no clean recovery path at this layer.
	_ = enc.Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg, typ, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	writeJSON(w, map[string]any{
		"error": map[string]any{"message": msg, "type": typ, "code": code, "param": nil},
	})
}

const version = "0.1.0-p1"

// keyIDFor mirrors legacy require_api_key's request.state.api_key_id: config
// api_keys first (cfg-<sha256[:8]>), then console-minted keys (their stable
// id), "" when the request presented no matching key.
func (s *Server) keyIDFor(r *http.Request) string {
	candidate := apikeys.Candidate(r.Header.Get("Authorization"), r.Header.Get)
	token := bearerTokenFromCandidate(candidate)
	if token == "" {
		return ""
	}
	if id := apikeys.ScopeIDFor(token, s.Config.APIKeys); id != "" {
		return id
	}
	if store := s.consoleKeyStore(); store != nil {
		if matched := store.Matches(token); matched != nil {
			return matched.ID
		}
	}
	return ""
}
