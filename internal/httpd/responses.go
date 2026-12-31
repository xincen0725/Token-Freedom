package httpd

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/compactionreport"
	"github.com/xincen0725/token-freedom/internal/service"
)

// handleResponses serves POST /v1/responses (the OpenAI Responses wire):
// direct mode parses the Responses body into the canonical request and
// renders the Responses SSE stream (response.created … response.completed)
// or, for stream=false, one buffered response JSON document; the legacy
// passthrough mode validates locally and forwards the verbatim body.
func (s *Server) handleResponses(w http.ResponseWriter, r *http.Request) {
	if s.Config.Backend == "go" && s.Config.ProvidersFile != "" && s.Registry != nil {
		s.handleResponsesDirect(w, r)
		return
	}
	s.handleResponsesLegacy(w, r)
}

func (s *Server) handleResponsesLegacy(w http.ResponseWriter, r *http.Request) {
	if !s.authorize(w, r) {
		return
	}
	raw, ok := readRawBody(w, r)
	if !ok {
		return
	}
	data, ok := decodeJSONObject(w, raw)
	if !ok {
		return
	}
	if _, err := service.ParseResponses(data, headerMap(r.Header)); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error(), "invalid_request_error", "invalid_request")
		return
	}
	url := strings.TrimRight(s.Config.LegacyBase, "/") + "/v1/responses"
	headers := map[string]string{
		"content-type": r.Header.Get("Content-Type"),
	}
	for _, name := range []string{"Authorization", "x-api-key", "api-key", "X-Request-Id"} {
		if value := r.Header.Get(name); value != "" {
			headers[strings.ToLower(name)] = value
		}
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

// handleResponsesDirect is the direct-engine OpenAI Responses endpoint: parse
// the Responses body, refuse a non-streaming turn when the operator switched
// on stream-only mode, then either stream Responses SSE frames or, for
// stream=false, buffer the turn into one response JSON document.
func (s *Server) handleResponsesDirect(w http.ResponseWriter, r *http.Request) {
	if !s.authorize(w, r) {
		return
	}
	raw, ok := readRawBody(w, r)
	if !ok {
		return
	}
	data, ok := decodeJSONObject(w, raw)
	if !ok {
		return
	}
	model := ""
	if text, ok := data["model"].(string); ok {
		model = text
	}
	parsed, err := service.ParseResponses(data, headerMap(r.Header))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error(), "invalid_request_error", "invalid_request")
		return
	}
	if s.Registry.StreamRequired(parsed) {
		writeErr(w, http.StatusBadRequest, service.StreamRequiredMessage, "invalid_request_error", "stream_required")
		return
	}
	report := &compactionreport.State{}
	if refusal := s.Registry.Preflight(model); refusal != nil {
		if refusal.RetryAfter != nil {
			w.Header().Set("Retry-After", fmt.Sprintf("%d", int(mathCeil(*refusal.RetryAfter))))
		}
		writeErr(w, refusal.Status, refusal.Message, refusal.Type, refusal.Code)
		return
	}
	if !parsed.Stream {
		s.serveBuffered(w, parsed, model, report, service.ProtocolResponses, s.keyIDFor(r))
		return
	}

	flusher, _ := w.(http.Flusher)
	started := false
	start := func() {
		if started {
			return
		}
		started = true
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")
		if value := report.HeaderValue(); value != "" {
			w.Header().Set(compactionreport.HeaderName, value)
		}
		w.WriteHeader(http.StatusOK)
	}
	out := func(frame string) error {
		start()
		return writeSSE(w, flusher, frame)
	}
	_, upstreamErr := s.Registry.ForwardWithOptions(parsed, model, out, report, service.ProtocolResponses, true, s.keyIDFor(r))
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
		log.Printf("direct responses %s: %v", model, upstreamErr)
		if !started {
			presented := service.PresentError(upstreamErr)
			writeErr(w, presented.Status, presented.Message, presented.Type, presented.Code)
			return
		}
		// Output already started: the sink rendered the Responses
		// response.failed frame and closed the stream; nothing follows.
		return
	}
	start()
}
