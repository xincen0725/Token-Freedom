// Package httpd wires the request router and the three P1 endpoints:
// /health, /v1/models and /debug/echo (debug-only, outside the frozen
// contract). x-request-id follows the frozen contract §3.3: echo the
// client header when present, otherwise mint 32 lowercase hex chars.
package httpd

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/apikeys"
	coreprotocol "github.com/xincen0725/token-freedom/internal/core/protocol"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
	"github.com/xincen0725/token-freedom/internal/modelcatalog"
	"github.com/xincen0725/token-freedom/internal/protocol"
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
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("GET /v1/models", s.handleModels)
	mux.HandleFunc("GET /debug/echo", s.handleDebugEcho)
	mux.HandleFunc("POST /api/console/settings/runtime", s.handleRuntimeUpdate)
	mux.HandleFunc("GET /api/console/settings/runtime", s.handleRuntimeView)
	if s.Console != nil {
		mux.HandleFunc("GET /console", s.handleConsole)
	}
	if s.Config.LegacyBase != "" {
		mux.HandleFunc("POST /v1/chat/completions", s.handleChatCompletionsLegacy)
	}
	return s.withRequestID(s.withAccessLog(mux))
}

// handleChatCompletionsLegacy is the P4-a passthrough shell: validate the
// request with the Go protocol parser (translation bugs pinned by diff
// tests), then forward the *verbatim* body to the still-running legacy
// gateway and stream the answer back unchanged. The old gateway remains the
// only production truth; every byte of the reply is its reply.
func (s *Server) handleChatCompletionsLegacy(w http.ResponseWriter, r *http.Request) {
	if len(s.Config.APIKeys) > 0 {
		if failure := apikeys.Check(
			r.Header.Get("Authorization"), s.Config.APIKeys, true, isLoopback(r),
		); failure != nil {
			writeErr(w, failure.Status, failure.Message, failure.Typ, failure.Code)
			return
		}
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

// handleRuntimeUpdate flips one runtime switch; body/query merged, query
// wins, unknown keys ignored, effective on the next request. Mirrors the
// legacy console_runtime_update answer shape.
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
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&payload)
	}
	query := r.URL.Query()
	merged := map[string]any{}
	for _, key := range []string{
		"context_compress_enabled", "context_compress_mode",
		"context_compress_trigger_percent", "tools_name_case",
	} {
		if value, found := payload[key]; found {
			merged[key] = value
		}
		if value := query.Get(key); value != "" {
			merged[key] = value
		}
	}
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{
		"ok":      true,
		"runtime": s.Settings.UpdateFrom(merged),
	})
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
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{"object": "list", "data": models})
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
