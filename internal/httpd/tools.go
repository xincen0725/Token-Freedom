package httpd

import (
	"encoding/json"
	"io"
	"math"
	"net/http"

	"github.com/xincen0725/token-freedom/internal/core/search"
	"github.com/xincen0725/token-freedom/internal/providers/agenticsearch"
	"github.com/xincen0725/token-freedom/internal/providers/tavily"
)

// Hooks mirroring the monkeypatched backends in legacy endpoint tests.
var (
	// TavilySearchFunc defaults to tavily.Search (test override allowed).
	TavilySearchFunc = tavily.Search
	// AgenticSearchFunc defaults to agenticsearch.Search (test override allowed).
	AgenticSearchFunc = func(query string) (search.Response, error) {
		return agenticsearch.Search(query, nil, 0, 0, nil)
	}
)

// isIntJSON mirrors Python `isinstance(v, int) and not isinstance(v, bool)` on a
// JSON-decoded number: integral float64 values within int64 range.
func isIntJSON(value any) (int, bool) {
	f, ok := value.(float64)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
		return 0, false
	}
	if f < -9000000000000000 || f > 9000000000000000 {
		return 0, false
	}
	return int(f), true
}

// handleAgenticSearchTool is legacy api/routes.py:agentic_search_tool
// (POST /v1/tools/agentic_search, require_api_key).
func (s *Server) handleAgenticSearchTool(w http.ResponseWriter, r *http.Request) {
	if !s.authorize(w, r) {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxPassThroughBody+1))
	if err != nil || int64(len(raw)) > maxPassThroughBody {
		writeErr(w, http.StatusBadRequest, "request body unreadable", "invalid_request_error", "invalid_request")
		return
	}
	payload := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &payload); err != nil {
			writeErr(w, http.StatusBadRequest, "request body must be a JSON object", "invalid_request_error", "invalid_request")
			return
		}
	}
	query := ""
	if value, ok := payload["query"].(string); ok {
		query = trimSpace(value)
	} else if value, exists := payload["query"]; exists && value != nil {
		// legacy str(payload.get("query") or "").strip()
		if s, isStr := value.(string); isStr {
			query = trimSpace(s)
		}
	}
	if query == "" {
		writeErr(w, http.StatusBadRequest, "query is required", "invalid_request_error", "invalid_request")
		return
	}
	result, err := AgenticSearchFunc(query)
	if err != nil {
		if searchErr, ok := err.(*search.Error); ok {
			if searchErr.Retryable {
				writeErr(w, http.StatusBadGateway, searchErr.Message, "upstream_error", "search_upstream_failed")
				return
			}
			writeErr(w, http.StatusBadRequest, searchErr.Message, "invalid_request_error", "search_failed")
			return
		}
		writeErr(w, http.StatusBadGateway, err.Error(), "upstream_error", "search_upstream_failed")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, result)
}

// handleTavilySearchTool is legacy api/routes.py:tavily_search_tool
// (POST /v1/tools/tavily_search, require_api_key).
func (s *Server) handleTavilySearchTool(w http.ResponseWriter, r *http.Request) {
	if !s.authorize(w, r) {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxPassThroughBody+1))
	if err != nil || int64(len(raw)) > maxPassThroughBody {
		writeErr(w, http.StatusBadRequest, "request body unreadable", "invalid_request_error", "invalid_request")
		return
	}
	payload := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &payload); err != nil {
			writeErr(w, http.StatusBadRequest, "request body must be a JSON object", "invalid_request_error", "invalid_request")
			return
		}
	}
	query := ""
	explicitKey := ""
	maxResults := 10
	searchDepth := ""
	topic := ""
	timeRange := ""
	country := ""
	language := ""
	var maxAgeHours *int
	if value, ok := payload["query"].(string); ok {
		query = trimSpace(value)
	}
	if value, ok := payload["api_key"].(string); ok {
		explicitKey = trimSpace(value)
	}
	if rawMax, ok := isIntJSON(payload["max_results"]); ok && rawMax > 0 {
		if rawMax > 20 {
			maxResults = 20
		} else {
			maxResults = rawMax
		}
	}
	if value, ok := payload["search_depth"].(string); ok {
		searchDepth = trimSpace(value)
	}
	if value, ok := payload["topic"].(string); ok {
		topic = trimSpace(value)
	}
	if value, ok := payload["time_range"].(string); ok {
		timeRange = trimSpace(value)
	}
	if value, ok := payload["country"].(string); ok {
		country = trimSpace(value)
	}
	if value, ok := payload["language"].(string); ok {
		language = trimSpace(value)
	}
	if rawAge, ok := isIntJSON(payload["max_age_hours"]); ok {
		maxAgeHours = &rawAge
	}
	if query == "" {
		writeErr(w, http.StatusBadRequest, "query is required", "invalid_request_error", "invalid_request")
		return
	}
	result, err := TavilySearchFunc(query, tavily.Options{
		APIKey:      explicitKey,
		SearchDepth: searchDepth,
		MaxResults:  maxResults,
		Topic:       topic,
		TimeRange:   timeRange,
		Country:     country,
		Language:    language,
		MaxAgeHours: maxAgeHours,
	})
	if err != nil {
		if searchErr, ok := err.(*search.Error); ok {
			if searchErr.Retryable {
				writeErr(w, http.StatusBadGateway, searchErr.Message, "upstream_error", "search_upstream_failed")
				return
			}
			writeErr(w, http.StatusBadRequest, searchErr.Message, "invalid_request_error", "search_failed")
			return
		}
		writeErr(w, http.StatusBadGateway, err.Error(), "upstream_error", "search_upstream_failed")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, result)
}
