// Package search holds the web-search result model shared by backends
// (legacy core/search.py, the subset the gateway currently needs).
package search

// ObjectSearch is the same object name the sidecar's web gateway uses.
const ObjectSearch = "web_search_result"

// MaxSources caps one response's source list.
const MaxSources = 20

// MaxTitleChars caps one source title.
const MaxTitleChars = 200

// DefaultMaxContentChars caps one hit's body.
const DefaultMaxContentChars = 30000

// Error is one search attempt failure. Retryable means "try again may work"
// (an upstream condition, not a bad request).
type Error struct {
	Message   string
	Retryable bool
}

func (e *Error) Error() string { return e.Message }

// NewError builds a search error.
func NewError(message string, retryable bool) *Error {
	return &Error{Message: message, Retryable: retryable}
}

// ResultItem is one source. Empty optional fields are omitted from JSON.
type ResultItem struct {
	Title            string `json:"title"`
	URL              string `json:"url"`
	Snippet          string `json:"snippet,omitempty"`
	Content          string `json:"content,omitempty"`
	Site             string `json:"site,omitempty"`
	Favicon          string `json:"favicon,omitempty"`
	PublishedDate    string `json:"published_date,omitempty"`
	Source           string `json:"source,omitempty"`
	ContentTruncated bool   `json:"content_truncated,omitempty"`
}

// Response is one backend answer.
type Response struct {
	Object    string              `json:"object"`
	Query     string              `json:"query,omitempty"`
	Results   []ResultItem        `json:"results"`
	ElapsedMS int                 `json:"elapsed_ms"`
	Degraded  bool                `json:"degraded"`
	Errors    []map[string]string `json:"errors,omitempty"`
}

// NewResponse builds an empty response with the shared object name.
func NewResponse() Response {
	return Response{Object: ObjectSearch, Results: []ResultItem{}}
}

// CapContent truncates content to limit runes, returning (text, truncated).
// A limit <= 0 leaves the content untouched (legacy cap_content counts Python
// characters, i.e. Unicode code points).
func CapContent(content string, limit int) (string, bool) {
	if limit <= 0 {
		return content, false
	}
	runes := []rune(content)
	if len(runes) <= limit {
		return content, false
	}
	return string(runes[:limit]), true
}
