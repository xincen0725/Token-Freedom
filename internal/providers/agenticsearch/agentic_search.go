// Package agenticsearch ports legacy providers/agentic_search.py: WorkBuddy
// cloud agentic_search client (one POST -> SSE stream -> done.synthesis).
//
// Failure policy mirrors the sidecar: 401/429 mean "this account is done for
// now", so the next account is tried (at most two accounts); a malformed
// answer or an empty synthesis is not an account problem and stops immediately.
package agenticsearch

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/search"
)

// Constants (legacy agentic_search.py lines 41-55).
const (
	SearchPath             = "/agenttool/v1/agentic_search"
	DefaultSearchMode      = 2
	DefaultTimeoutSeconds  = 120.0
	TimeoutMaxSeconds      = 300.0
	DefaultAccountsDir     = "data/workbuddy/accounts"
	AccountsEnv            = "APIHUB_AGENTIC_ACCOUNTS"
	ModeEnv                = "APIHUB_AGENTIC_SEARCH_MODE"
	TimeoutEnv             = "APIHUB_AGENTIC_TIMEOUT"
	DefaultMaxContentChars = 30000
)

func envNumber(name string, defaultValue, minimum float64) float64 {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return defaultValue
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return defaultValue
	}
	if v >= minimum {
		return v
	}
	return defaultValue
}

// AccountsDir is legacy accounts_dir().
func AccountsDir() string {
	if dir := os.Getenv(AccountsEnv); dir != "" {
		return dir
	}
	return DefaultAccountsDir
}

func searchMode() int { return int(envNumber(ModeEnv, DefaultSearchMode, 0)) }

func timeoutSeconds() float64 {
	v := envNumber(TimeoutEnv, DefaultTimeoutSeconds, 5.0)
	if v > TimeoutMaxSeconds {
		v = TimeoutMaxSeconds
	}
	return v
}

func pyStr(value any) string {
	switch typed := value.(type) {
	case nil:
		return "None"
	case string:
		return typed
	case bool:
		if typed {
			return "True"
		}
		return "False"
	case float64:
		if typed == float64(int64(typed)) {
			return strconv.FormatInt(int64(typed), 10)
		}
		return strconv.FormatFloat(typed, 'f', -1, 64)
	}
	return fmt.Sprint(value)
}

// LoadAccounts reads every *.json account file (sorted) that is enabled, has
// accessToken+domain and is not expired. A malformed file is skipped.
func LoadAccounts(directory string) []map[string]any {
	root := directory
	if root == "" {
		root = AccountsDir()
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	names := []string{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	now := float64(time.Now().Unix())
	usable := []map[string]any{}
	for _, name := range names {
		raw, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			continue
		}
		var anyData any
		if err := json.Unmarshal(raw, &anyData); err != nil {
			continue
		}
		data, ok := anyData.(map[string]any)
		if !ok {
			continue
		}
		token := strings.TrimSpace(pyStr(data["accessToken"]))
		domain := strings.TrimSpace(pyStr(data["domain"]))
		if token == "" || domain == "" || token == "None" {
			continue
		}
		if enabled, present := data["enabled"].(bool); present && !enabled {
			continue
		}
		if expires, ok := data["expiresAt"].(float64); ok && expires != 0 && expires <= now {
			continue
		}
		usable = append(usable, data)
	}
	return usable
}

func bodyOf(query, realm string) map[string]any {
	bizVia := "public"
	if realm == "cn" {
		bizVia = "internal"
	}
	return map[string]any{
		"query":       query,
		"search_mode": searchMode(),
		"stream":      true,
		"biz_via":     bizVia,
	}
}

// Transport is the HTTP seam for tests (nil uses net/http with timeout).
type Transport interface {
	StreamPost(url string, headers map[string]string, body []byte, timeout time.Duration) (status int, chunks [][]byte, err error)
}

type httpTransport struct{}

func (httpTransport) StreamPost(rawURL string, headers map[string]string, body []byte, timeout time.Duration) (int, [][]byte, error) {
	client := &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequest("POST", rawURL, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	chunks := [][]byte{}
	reader := make([]byte, 65536)
	for {
		n, readErr := resp.Body.Read(reader)
		if n > 0 {
			chunks = append(chunks, append([]byte(nil), reader[:n]...))
		}
		if readErr != nil {
			if readErr != io.EOF {
				return resp.StatusCode, chunks, readErr
			}
			break
		}
	}
	return resp.StatusCode, chunks, nil
}

func isTimeoutErr(err error) bool {
	if err == nil {
		return false
	}
	if netErr, ok := err.(interface{ Timeout() bool }); ok && netErr.Timeout() {
		return true
	}
	return false
}

// readSynthesis is legacy _read_synthesis(account, query, timeout).
func readSynthesis(account map[string]any, query string, timeout float64, transport Transport) (string, error) {
	domain := strings.TrimSpace(pyStr(account["domain"]))
	realm := strings.TrimSpace(pyStr(account["realm"]))
	token := strings.TrimSpace(pyStr(account["accessToken"]))
	rawURL := "https://" + domain + SearchPath
	headers := map[string]string{
		"Authorization": "Bearer " + token,
		"Accept":        "text/event-stream",
		"Content-Type":  "application/json; charset=utf-8",
	}
	body, _ := json.Marshal(bodyOf(query, realm))
	if transport == nil {
		transport = httpTransport{}
	}
	deadline := time.Now().Add(time.Duration(timeout * float64(time.Second)))
	status, chunks, err := transport.StreamPost(rawURL, headers, body, time.Duration(timeout*float64(time.Second)))
	if err != nil {
		if isTimeoutErr(err) || time.Now().After(deadline) {
			return "", search.NewError("agentic search timed out: "+err.Error(), true)
		}
		return "", search.NewError("agentic search transport failed: "+err.Error(), true)
	}
	if status == 401 || status == 429 {
		return "", search.NewError(fmt.Sprintf("agentic search account rejected (HTTP %d)", status), true)
	}
	if status >= 400 {
		return "", search.NewError(fmt.Sprintf("agentic search upstream HTTP %d", status), false)
	}
	synthesis := ""
	for _, frame := range search.SSEFrames(chunks) {
		eventName, data := search.ParseSSEFrame(frame)
		if eventName != "done" || data == "" {
			continue
		}
		var payload any
		if err := json.Unmarshal([]byte(data), &payload); err != nil {
			continue
		}
		object, ok := payload.(map[string]any)
		if !ok {
			continue
		}
		syn, _ := object["synthesis"].(map[string]any)
		if syn == nil {
			continue
		}
		text := ""
		if value := syn["content"]; value != nil {
			text = pyStr(value)
		}
		if text != "" {
			synthesis = text
		}
	}
	if time.Now().After(deadline) {
		return "", search.NewError("agentic search timed out", true)
	}
	if strings.TrimSpace(synthesis) == "" {
		return "", search.NewError("agentic search returned no synthesis", false)
	}
	return search.CleanSynthesis(synthesis), nil
}

// RunFn is the injectable account runner (legacy monkeypatch of _read_synthesis).
type RunFn func(account map[string]any, query string, timeout float64) (string, error)

// SearchWithRunner runs the legacy search() retry/mapping policy with an
// injectable runner.
func SearchWithRunner(query string, accounts []map[string]any, timeout float64, maxContentChars int, run RunFn) (search.Response, error) {
	return searchWith(query, accounts, timeout, maxContentChars, run)
}

// Search is legacy agentic_search.search(query, *, accounts=None, timeout=None,
// max_content_chars=DEFAULT_MAX_CONTENT_CHARS): runs one deep search trying at
// most two accounts.
func Search(query string, accounts []map[string]any, timeout float64, maxContentChars int, transport Transport) (search.Response, error) {
	return searchWith(query, accounts, timeout, maxContentChars, func(account map[string]any, query string, timeout float64) (string, error) {
		return readSynthesis(account, query, timeout, transport)
	})
}

func searchWith(query string, accounts []map[string]any, timeout float64, maxContentChars int, run RunFn) (search.Response, error) {
	started := time.Now()
	text := strings.TrimSpace(query)
	if len([]rune(text)) < 2 {
		return search.Response{}, search.NewError("query must be at least 2 characters", false)
	}
	pool := accounts
	if pool == nil {
		pool = LoadAccounts("")
	}
	if len(pool) == 0 {
		return search.Response{}, search.NewError("no usable WorkBuddy account for agentic search", false)
	}
	limit := timeout
	if limit == 0 {
		limit = timeoutSeconds()
	}
	if maxContentChars == 0 {
		maxContentChars = DefaultMaxContentChars
	}
	var last *search.Error
	synthesis := ""
	tryCount := 2
	if len(pool) < tryCount {
		tryCount = len(pool)
	}
	for _, account := range pool[:tryCount] {
		result, err := run(account, text, limit)
		if err != nil {
			if searchErr, ok := err.(*search.Error); ok {
				last = searchErr
				if !searchErr.Retryable {
					break
				}
				continue
			}
			last = search.NewError(err.Error(), true)
			continue
		}
		synthesis = result
		break
	}
	if synthesis == "" {
		if last != nil {
			return search.Response{}, last
		}
		return search.Response{}, search.NewError("agentic search failed on every account", true)
	}

	sources := search.ExtractSources(synthesis)
	capped, truncated := search.CapContent(synthesis, maxContentChars)
	results := []search.ResultItem{}
	agenticSource := search.StrPtr("agentic")
	if len(sources) > 0 {
		for index, source := range sources {
			title := source["title"]
			if title == "" {
				title = source["url"]
			}
			var contentPtr *string
			if index == 0 {
				contentCopy := capped
				contentPtr = &contentCopy
			}
			results = append(results, search.ResultItem{
				Title:            title,
				URL:              source["url"],
				Content:          contentPtr,
				Source:           agenticSource,
				ContentTruncated: truncated && index == 0,
			})
		}
	} else {
		results = append(results, search.ResultItem{
			Title:            "WorkBuddy agentic search synthesis (no sources cited)",
			URL:              "",
			Content:          &capped,
			Source:           agenticSource,
			ContentTruncated: truncated,
		})
	}
	queryCopy := text
	return search.Response{
		Object:    search.ObjectSearch,
		Query:     &queryCopy,
		Results:   results,
		ElapsedMS: int(time.Since(started).Seconds() * 1000),
		Errors:    []map[string]string{},
	}, nil
}
