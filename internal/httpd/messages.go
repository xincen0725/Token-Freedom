package httpd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/apikeys"
	"github.com/xincen0725/token-freedom/internal/core/compactionreport"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/service"
)

// authorize enforces the configured bearer/x-api-key credentials before any
// direct or passthrough work starts: the same decision ladder apikeys.Check
// pins, with the Anthropic SDK header fallback legacy require_api_key reads.
func (s *Server) authorize(w http.ResponseWriter, r *http.Request) bool {
	if len(s.Config.APIKeys) == 0 {
		return true
	}
	candidate := apikeys.Candidate(r.Header.Get("Authorization"), r.Header.Get)
	failure := apikeys.Check(candidate, s.Config.APIKeys, true, isLoopback(r))
	if failure == nil {
		return true
	}
	// Console-minted keys live outside config.toml; legacy require_api_key
	// consults them last, after config api_keys and key policies, so a config
	// entry can always shadow one.
	if token := bearerTokenFromCandidate(candidate); token != "" {
		if store := s.consoleKeyStore(); store != nil && store.Matches(token) != nil {
			return true
		}
	}
	writeErr(w, failure.Status, failure.Message, failure.Typ, failure.Code)
	return false
}

// bearerTokenFromCandidate extracts the token from a Candidate() value.
func bearerTokenFromCandidate(candidate string) string {
	scheme, token, hasToken := strings.Cut(strings.TrimSpace(candidate), " ")
	if !hasToken || !strings.EqualFold(scheme, "bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

// readRawBody reads the request body under the shared passthrough ceiling.
func readRawBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxPassThroughBody+1))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "request body unreadable", "invalid_request_error", "invalid_request")
		return nil, false
	}
	if len(raw) > maxPassThroughBody {
		writeErr(w, http.StatusRequestEntityTooLarge,
			fmt.Sprintf("request body exceeds %d bytes", maxPassThroughBody),
			"invalid_request_error", "payload_too_large")
		return nil, false
	}
	return raw, true
}

// decodeJSONObject decodes the body into the top-level JSON object both
// Anthropic Messages and OpenAI chat endpoints require.
func decodeJSONObject(w http.ResponseWriter, raw []byte) (map[string]any, bool) {
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		writeErr(w, http.StatusBadRequest, "request body must be valid JSON",
			"invalid_request_error", "invalid_request")
		return nil, false
	}
	return data, true
}

// handleMessages serves POST /v1/messages (the Anthropic Messages wire):
// direct mode parses the Anthropic body into the canonical request and
// renders the Anthropic stream or buffered message document; the legacy
// passthrough mode validates locally and forwards the verbatim body.
func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request) {
	if s.Config.Backend == "go" && s.Config.ProvidersFile != "" && s.Registry != nil {
		s.handleMessagesDirect(w, r)
		return
	}
	s.handleMessagesLegacy(w, r)
}

func (s *Server) handleMessagesLegacy(w http.ResponseWriter, r *http.Request) {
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
	if _, err := service.ParseMessages(data, headerMap(r.Header)); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error(), "invalid_request_error", "invalid_request")
		return
	}
	url := strings.TrimRight(s.Config.LegacyBase, "/") + "/v1/messages"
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
	w.Header().Set("Content-Type", firstNonEmpty(response.Headers["content-type"], response.Headers["Content-Type"], "application/json"))
	if value := firstNonEmpty(response.Headers["x-request-id"], response.Headers["X-Request-Id"]); value != "" {
		w.Header().Set("x-request-id", value)
	}
	w.WriteHeader(response.StatusCode)
	_, _ = w.Write(response.Body)
}

// handleMessagesDirect is the direct-engine Anthropic endpoint: parse the
// Anthropic body, refuse a non-streaming turn when the operator switched on
// stream-only mode, then either stream Anthropic SSE events (message_start /
// content_block_* / message_delta / message_stop) or, for stream=false,
// buffer the turn into one message JSON document.
func (s *Server) handleMessagesDirect(w http.ResponseWriter, r *http.Request) {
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
	parsed, err := service.ParseMessages(data, headerMap(r.Header))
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
		s.serveBuffered(w, parsed, model, report, service.ProtocolMessages, s.keyIDFor(r))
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
	_, upstreamErr := s.Registry.ForwardWithOptions(parsed, model, out, report, service.ProtocolMessages, true, s.keyIDFor(r))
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
		log.Printf("direct messages %s: %v", model, upstreamErr)
		if !started {
			presented := service.PresentError(upstreamErr)
			writeErr(w, presented.Status, presented.Message, presented.Type, presented.Code)
			return
		}
		// Output already started: the sink rendered the Anthropic error
		// frame (event: error ...) and ended the stream; nothing follows.
		return
	}
	start()
}

// serveBuffered collects a non-streaming turn and writes the single JSON
// document the protocol's buffered renderer produces (legacy collect +
// messages_response / chat_completion_response). Failures keep the legacy
// api_error_for_event presentation: status/type from the event-code table,
// code/message preserved, no adapter Retry-After.
func (s *Server) serveBuffered(w http.ResponseWriter, parsed contracts.CanonicalRequest, model string, report *compactionreport.State, protocol service.SinkProtocol, keyIDs ...string) {
	var document strings.Builder
	_, err := s.Registry.ForwardWithOptions(parsed, model, func(chunk string) error {
		document.WriteString(chunk)
		return nil
	}, report, protocol, false, keyIDs...)
	if err != nil {
		var refusal *service.RefusalError
		if errors.As(err, &refusal) {
			if refusal.RetryAfter != nil {
				w.Header().Set("Retry-After", fmt.Sprintf("%d", int(mathCeil(*refusal.RetryAfter))))
			}
			writeErr(w, refusal.Status, refusal.Message, refusal.Type, refusal.Code)
			return
		}
		presented := service.PresentError(err)
		writeErr(w, presented.Status, presented.Message, presented.Type, presented.Code)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if value := report.HeaderValue(); value != "" {
		w.Header().Set(compactionreport.HeaderName, value)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, document.String())
}
