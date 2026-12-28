package classify

// APIError is the classified gateway error envelope (legacy errors.ApiError
// and its subclasses). It is what the HTTP layer renders when an adapter or
// in-stream error frame reaches the route boundary.
type APIError struct {
	Status  int
	Code    string
	Type    string
	Message string
	// Headers carries per-error response headers (today only Retry-After).
	Headers map[string]string
	// Retryable mirrors the verdict when one was attached.
	Retryable bool
	// Decision is the classified verdict this error was rendered from, when
	// there was one (legacy ApiError.decision).
	Decision *FailureDecision
}

func (e *APIError) Error() string { return e.Message }

// HTTPStatus exposes the typed status the dispatch layer surfaces.
func (e *APIError) HTTPStatus() int { return e.Status }

// eventCodeEntry is one row of legacy _EVENT_CODES: the HTTP envelope an
// in-stream ERROR frame maps to when it is raised before any output.
type eventCodeEntry struct {
	Status int
	Type   string
}

var eventCodeTable = map[string]eventCodeEntry{
	"auth_expired":          {401, "authentication_error"},
	"quota_exhausted":       {402, "quota_error"},
	"risk_control":          {403, "permission_error"},
	"permission_denied":     {403, "permission_error"},
	"model_not_entitled":    {403, "permission_error"},
	"rate_limited":          {429, "rate_limit_error"},
	"request_rate_limited":  {429, "rate_limit_error"},
	"model_daily_limit":     {429, "rate_limit_error"},
	"too_many_sessions":     {429, "rate_limit_error"},
	"plan_not_activated":    {403, "permission_error"},
	"model_error":           {502, "upstream_error"},
	"model_unavailable":     {400, "invalid_request_error"},
	"invalid_request":       {400, "invalid_request_error"},
	"content_filtered":      {400, "invalid_request_error"},
	"protocol_error":        {502, "upstream_error"},
	"upstream_timeout":      {504, "upstream_error"},
	"upstream_disconnected": {502, "upstream_error"},
	"function_degraded":     {503, "upstream_error"},
}

// APIErrorForEvent ports classify.api_error_for_event: an in-stream ERROR
// frame raised before any output becomes a real HTTP error with the table's
// status and type; unknown codes fall back to 502 upstream_error while the
// original code is preserved verbatim.
func APIErrorForEvent(code, message string) *APIError {
	if entry, ok := eventCodeTable[code]; ok {
		return &APIError{Status: entry.Status, Code: code, Type: entry.Type, Message: message}
	}
	preserved := code
	if preserved == "" {
		preserved = "upstream_error"
	}
	return &APIError{Status: 502, Code: preserved, Type: "upstream_error", Message: message}
}
