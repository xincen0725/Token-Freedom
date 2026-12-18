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
	"net/http"
	"time"

	"github.com/xincen0725/token-freedom/internal/modelcatalog"
	"github.com/xincen0725/token-freedom/internal/protocol"
)

type Config struct {
	ModelsDir string
}

// Server assembles the stdlib mux with method-aware route patterns
// (Go 1.22+), then layers request-id and access-log middlewares on top.
type Server struct {
	Config Config
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("GET /v1/models", s.handleModels)
	mux.HandleFunc("GET /debug/echo", s.handleDebugEcho)
	return s.withRequestID(s.withAccessLog(mux))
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
