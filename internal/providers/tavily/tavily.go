// Package tavily ports legacy providers/tavily_search.py: the flat-list web
// search backend (POST https://api.tavily.com/search) with a least-used key
// pool persisted per UTC month.
//
// Status mapping follows Tavily's own codes: 401 bad key (not retryable),
// 429 rate limit (retryable), 432/433/434 plan limit (retire the key,
// retryable), 400/422 malformed request (not retryable, keeps upstream
// detail), other >=400 generic upstream error. No LLM synthesis: include_answer
// is off on purpose.
package tavily

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/search"
)

// SearchURL is the Tavily endpoint (a variable so tests can point it at a
// local server).
var SearchURL = "https://api.tavily.com/search"

// Defaults and limits.
const (
	DefaultSearchDepth    = "basic"
	DefaultMaxResults     = 10
	MaxResultsCeiling     = 20
	MaxHitsPerSite        = 2
	DefaultTimeoutSeconds = 30.0
	TimeoutMaxSeconds     = 120.0
	MonthlyQuota          = 1000
	StateVersion          = 1
	DefaultKeyFile        = "data/tavily.json"
)

// Env knobs.
const (
	KeyEnv     = "TAVILY_API_KEY"
	KeyFileEnv = "APIHUB_TAVILY_KEY_FILE"
	StateEnv   = "APIHUB_TAVILY_STATE"
	DepthEnv   = "APIHUB_TAVILY_DEPTH"
	TimeoutEnv = "APIHUB_TAVILY_TIMEOUT"
)

// SearchDepths are the depths Tavily accepts.
var SearchDepths = map[string]bool{"basic": true, "advanced": true, "fast": true, "ultra-fast": true}

// CreditsPerDepth is what one search costs per depth.
var CreditsPerDepth = map[string]int{"basic": 1, "fast": 1, "ultra-fast": 1, "advanced": 2}

// pyStr mirrors Python str(value) for the JSON shapes encountered here.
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
	case map[string]any:
		raw, _ := json.Marshal(typed)
		return string(raw)
	case []any:
		raw, _ := json.Marshal(typed)
		return string(raw)
	}
	return fmt.Sprint(value)
}

func pyTruthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0
	case map[string]any:
		return len(typed) > 0
	case []any:
		return len(typed) > 0
	}
	return true
}

func envNumber(name string, fallback, minimum float64) float64 {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return fallback
	}
	if value < minimum {
		return fallback
	}
	return value
}

func timeoutSeconds() float64 {
	value := envNumber(TimeoutEnv, DefaultTimeoutSeconds, 5.0)
	if value > TimeoutMaxSeconds {
		return TimeoutMaxSeconds
	}
	return value
}

func depthFromEnv() string {
	value := strings.ToLower(strings.TrimSpace(os.Getenv(DepthEnv)))
	if SearchDepths[value] {
		return value
	}
	return DefaultSearchDepth
}

// KeyFile is the JSON key file path (APIHUB_TAVILY_KEY_FILE overrides).
func KeyFile() string {
	if override := os.Getenv(KeyFileEnv); override != "" {
		return override
	}
	return DefaultKeyFile
}

// StateFile is where per-key usage is remembered.
func StateFile() string {
	if override := strings.TrimSpace(os.Getenv(StateEnv)); override != "" {
		return override
	}
	return filepath.Join(filepath.Dir(KeyFile()), "tavily-usage.json")
}

// LoadKeys returns every usable API key in file order. The file wins when it
// has keys; TAVILY_API_KEY is the fallback. Both {"api_keys":[...]} and
// {"api_key":"..."} shapes are accepted; a single key is prepended.
func LoadKeys() []string {
	path := KeyFile()
	var data any
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &data)
	}
	keys := []string{}
	if object, ok := data.(map[string]any); ok {
		if many, ok := object["api_keys"].([]any); ok {
			for _, item := range many {
				if !pyTruthy(item) {
					continue
				}
				text := strings.TrimSpace(pyStr(item))
				if text != "" {
					keys = append(keys, text)
				}
			}
		}
		var one any
		if value := object["api_key"]; pyTruthy(value) {
			one = value
		} else if value := object["apiKey"]; pyTruthy(value) {
			one = value
		}
		if one != nil {
			text := strings.TrimSpace(pyStr(one))
			if text != "" && !containsString(keys, text) {
				keys = append([]string{text}, keys...)
			}
		}
	}
	if len(keys) == 0 {
		if fromEnv := strings.TrimSpace(os.Getenv(KeyEnv)); fromEnv != "" {
			keys = append(keys, fromEnv)
		}
	}
	seen := map[string]bool{}
	unique := []string{}
	for _, key := range keys {
		if key != "" && !seen[key] {
			seen[key] = true
			unique = append(unique, key)
		}
	}
	return unique
}

// LoadKey returns the first usable key.
func LoadKey() string {
	keys := LoadKeys()
	if len(keys) == 0 {
		return ""
	}
	return keys[0]
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

func monthStamp(unix float64) string {
	return time.Unix(int64(unix), 0).UTC().Format("2006-01")
}

// KeyPool rotates Tavily keys, spreading the monthly quota evenly by
// least-used-first selection. A key answering 401 is retired for the process;
// a 429/432/433 key is parked until the next month. Counters persist to disk.
type KeyPool struct {
	mu    sync.Mutex
	keys  []string
	path  string
	quota int
	clock func() float64
	dead  map[string]bool
	usage map[string]map[string]int
}

// NewKeyPool builds a pool; nil keys read LoadKeys(), path "" disables
// persistence, quota 0 uses MonthlyQuota, clock nil uses time.Now.
func NewKeyPool(keys []string, path string, quota int, clock func() float64) *KeyPool {
	if keys == nil {
		keys = LoadKeys()
	}
	filtered := []string{}
	for _, key := range keys {
		if key != "" {
			filtered = append(filtered, key)
		}
	}
	if path == "" {
		path = StateFile()
	}
	if quota <= 0 {
		quota = MonthlyQuota
	}
	if clock == nil {
		clock = func() float64 { return float64(time.Now().Unix()) }
	}
	pool := &KeyPool{
		keys: filtered, path: path, quota: quota, clock: clock,
		dead: map[string]bool{}, usage: map[string]map[string]int{},
	}
	pool.load()
	return pool
}

func (p *KeyPool) now() float64 { return p.clock() }

func (p *KeyPool) stamp() string { return monthStamp(p.now()) }

func (p *KeyPool) load() {
	if p.path == "" {
		return
	}
	raw, err := os.ReadFile(p.path)
	if err != nil {
		return
	}
	var data any
	if err := json.Unmarshal(raw, &data); err != nil {
		return
	}
	object, ok := data.(map[string]any)
	if !ok {
		return
	}
	if usage, ok := object["usage"].(map[string]any); ok {
		for month, rawTable := range usage {
			table, ok := rawTable.(map[string]any)
			if !ok {
				continue
			}
			counts := map[string]int{}
			for key, rawCount := range table {
				switch typed := rawCount.(type) {
				case float64:
					counts[key] = int(typed)
				case int:
					counts[key] = typed
				}
			}
			p.usage[month] = counts
		}
	}
	if dead, ok := object["dead"].([]any); ok {
		for _, item := range dead {
			p.dead[pyStr(item)] = true
		}
	}
}

func (p *KeyPool) save() {
	if p.path == "" {
		return
	}
	dead := make([]string, 0, len(p.dead))
	for key := range p.dead {
		dead = append(dead, key)
	}
	sort.Strings(dead)
	usage := p.usage
	if usage == nil {
		usage = map[string]map[string]int{}
	}
	payload := struct {
		Version int                       `json:"version"`
		Usage   map[string]map[string]int `json:"usage"`
		Dead    []string                  `json:"dead"`
	}{Version: StateVersion, Usage: usage, Dead: dead}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(p.path), 0o755); err != nil {
		return
	}
	ext := filepath.Ext(p.path)
	tmp := strings.TrimSuffix(p.path, ext) + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, p.path)
}

func (p *KeyPool) table(month string) map[string]int {
	table, ok := p.usage[month]
	if !ok {
		table = map[string]int{}
		p.usage[month] = table
	}
	return table
}

// Used is how many credits key spent this UTC month.
func (p *KeyPool) Used(key string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.table(p.stamp())[key]
}

// Remaining is this key's leftover monthly credits (never below zero).
func (p *KeyPool) Remaining(key string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	left := p.quota - p.table(p.stamp())[key]
	if left < 0 {
		return 0
	}
	return left
}

// Exhausted reports whether key is retired or has spent its monthly quota.
func (p *KeyPool) Exhausted(key string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.dead[key] || p.table(p.stamp())[key] >= p.quota
}

// Acquire picks the least-used live key, counts credits against it and saves.
func (p *KeyPool) Acquire(credits int) (string, error) {
	if credits < 1 {
		credits = 1
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	month := p.stamp()
	table := p.table(month)
	live := []string{}
	for _, key := range p.keys {
		if !p.dead[key] {
			live = append(live, key)
		}
	}
	if len(live) == 0 {
		return "", search.NewError("every Tavily key is retired (rejected credentials)", false)
	}
	sort.SliceStable(live, func(i, j int) bool { return table[live[i]] < table[live[j]] })
	pick := live[0]
	if table[pick] >= p.quota {
		return "", search.NewError(fmt.Sprintf("every Tavily key has spent its monthly quota (%d credits each)", p.quota), false)
	}
	table[pick] += credits
	p.save()
	return pick, nil
}

// Settle sets key's usage to what the upstream reported it charged.
func (p *KeyPool) Settle(key string, credits int) {
	if credits < 0 {
		credits = 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.table(p.stamp())[key] = credits
	p.save()
}

// Refund gives back one credit after an upstream call failed before work.
func (p *KeyPool) Refund(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	table := p.table(p.stamp())
	if table[key] > 0 {
		table[key]--
		p.save()
	}
}

// Retire parks key for the rest of the month / process.
func (p *KeyPool) Retire(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.dead[key] {
		p.dead[key] = true
		p.save()
	}
}

// Snapshot returns per-key usage for the console; keys are masked.
func (p *KeyPool) Snapshot() []map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	month := p.stamp()
	table := p.table(month)
	out := make([]map[string]any, 0, len(p.keys))
	for _, key := range p.keys {
		runes := []rune(key)
		head := runes
		if len(head) > 6 {
			head = head[:6]
		}
		masked := string(head) + "..."
		if len(runes) > 20 {
			masked = string(runes[:12]) + "..." + string(runes[len(runes)-4:])
		}
		remaining := p.quota - table[key]
		if remaining < 0 {
			remaining = 0
		}
		out = append(out, map[string]any{
			"key": masked, "used": table[key], "quota": p.quota,
			"remaining": remaining, "retired": p.dead[key], "month": month,
		})
	}
	return out
}

// Len is the configured key count.
func (p *KeyPool) Len() int { return len(p.keys) }

var (
	poolMu sync.Mutex
	shared *KeyPool
)

// Pool returns the process-wide lazily-built pool.
func Pool() *KeyPool {
	poolMu.Lock()
	defer poolMu.Unlock()
	if shared == nil {
		shared = NewKeyPool(nil, "", 0, nil)
	}
	return shared
}

// ResetPool drops the cached pool so the next call re-reads keys and counters.
func ResetPool() {
	poolMu.Lock()
	defer poolMu.Unlock()
	shared = nil
}

// Options are the search knobs (legacy search() keyword arguments).
type Options struct {
	APIKey          string
	SearchDepth     string
	MaxResults      int
	IncludeDomains  []string
	ExcludeDomains  []string
	Topic           string
	TimeRange       string
	Country         string
	Language        string
	MaxAgeHours     *int
	TimeoutSeconds  float64
	MaxContentChars int
}

// Doer is the HTTP seam used by search (http.Client satisfies it).
type Doer interface {
	Do(req *http.Request) (*http.Response, error)
}

func buildBody(query, depth string, maxResults int, opts Options) map[string]any {
	limit := maxResults
	if limit > MaxResultsCeiling {
		limit = MaxResultsCeiling
	}
	if limit < 1 {
		limit = 1
	}
	topic := opts.Topic
	body := map[string]any{
		"query":                  query,
		"search_depth":           depth,
		"max_results":            limit,
		"include_answer":         false,
		"include_raw_content":    false,
		"include_images":         false,
		"include_favicon":        true,
		"include_published_date": true,
		"include_usage":          true,
	}
	if topic != "" && topic != "general" {
		body["topic"] = topic
	}
	if opts.TimeRange != "" {
		body["time_range"] = opts.TimeRange
	}
	if len(opts.IncludeDomains) > 0 {
		body["include_domains"] = opts.IncludeDomains
	}
	if len(opts.ExcludeDomains) > 0 {
		body["exclude_domains"] = opts.ExcludeDomains
	}
	if opts.Country != "" && (topic == "" || topic == "general") {
		body["country"] = strings.ToLower(strings.TrimSpace(opts.Country))
	}
	if opts.Language != "" {
		body["language"] = strings.TrimSpace(opts.Language)
	}
	if opts.MaxAgeHours != nil {
		value := *opts.MaxAgeHours
		if value >= -1 && value <= 720 {
			body["max_age_hours"] = value
		}
	}
	return body
}

func rowsOf(payload map[string]any) []map[string]any {
	raw, ok := payload["results"].([]any)
	if !ok {
		return nil
	}
	out := []map[string]any{}
	for _, item := range raw {
		if row, ok := item.(map[string]any); ok {
			out = append(out, row)
		}
	}
	return out
}

func creditsOf(payload map[string]any) int {
	usage, ok := payload["usage"].(map[string]any)
	if !ok {
		return -1
	}
	value, ok := usage["credits"]
	if !ok {
		return -1
	}
	switch typed := value.(type) {
	case bool:
		return -1
	case float64:
		charged := int(typed)
		if charged < 0 {
			return 0
		}
		return charged
	case int:
		if typed < 0 {
			return 0
		}
		return typed
	}
	return -1
}

func siteOf(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	host := strings.ToLower(parsed.Host)
	if host == "" {
		return ""
	}
	if strings.HasPrefix(host, "www.") {
		return host[4:]
	}
	return host
}

func canonicalURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	host := strings.ToLower(parsed.Host)
	if strings.HasPrefix(host, "www.") {
		host = host[4:]
	}
	path := strings.TrimRight(parsed.Path, "/")
	if path == "" {
		path = "/"
	}
	query := ""
	if parsed.RawQuery != "" {
		query = "?" + parsed.RawQuery
	}
	return host + path + query
}

func headRunes(text string, count int) string {
	runes := []rune(text)
	if len(runes) <= count {
		return text
	}
	return string(runes[:count])
}

func firstLineDetail(body string) string {
	return strings.ReplaceAll(headRunes(body, 300), "\n", " ")
}

func isTimeout(err error) bool {
	var netErr interface{ Timeout() bool }
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	return false
}

// Search runs one Tavily search through the process-wide key pool (or the
// explicit APIKey when supplied, which is never counted).
func Search(query string, opts Options) (search.Response, error) {
	limit := opts.TimeoutSeconds
	if limit <= 0 {
		limit = timeoutSeconds()
	}
	client := &http.Client{
		Timeout: time.Duration(limit * float64(time.Second)),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return SearchWith(query, opts, client)
}

// SearchWith is Search with an injectable HTTP doer (tests use a fake).
func SearchWith(query string, opts Options, doer Doer) (search.Response, error) {
	started := time.Now()
	text := strings.TrimSpace(query)
	if text == "" {
		return search.Response{}, search.NewError("query must not be empty", false)
	}

	explicit := strings.TrimSpace(opts.APIKey)
	depth := strings.ToLower(strings.TrimSpace(opts.SearchDepth))
	if depth == "" {
		depth = depthFromEnv()
	}
	if !SearchDepths[depth] {
		depth = DefaultSearchDepth
	}

	var rotation *KeyPool
	key := ""
	if explicit != "" {
		key = explicit
	} else {
		rotation = Pool()
		if rotation.Len() == 0 {
			return search.Response{}, search.NewError(
				fmt.Sprintf("no Tavily API key (set %s or write %s)", KeyEnv, KeyFile()), false)
		}
		credits := CreditsPerDepth[depth]
		if credits == 0 {
			credits = 1
		}
		acquired, err := rotation.Acquire(credits)
		if err != nil {
			return search.Response{}, err
		}
		key = acquired
	}

	maxResults := opts.MaxResults
	if maxResults == 0 {
		maxResults = DefaultMaxResults
	}
	maxChars := opts.MaxContentChars
	if maxChars == 0 {
		maxChars = search.DefaultMaxContentChars
	}
	body := buildBody(text, depth, maxResults, opts)
	rawBody, _ := json.Marshal(body)
	request, err := http.NewRequest("POST", SearchURL, bytes.NewReader(rawBody))
	if err != nil {
		if rotation != nil {
			rotation.Refund(key)
		}
		return search.Response{}, search.NewError("tavily search transport failed: "+err.Error(), true)
	}
	request.Header.Set("Authorization", "Bearer "+key)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	response, err := doer.Do(request)
	if err != nil {
		if rotation != nil {
			rotation.Refund(key)
		}
		if isTimeout(err) {
			return search.Response{}, search.NewError("tavily search timed out: "+err.Error(), true)
		}
		return search.Response{}, search.NewError("tavily search transport failed: "+err.Error(), true)
	}
	defer response.Body.Close()
	responseBody, _ := io.ReadAll(response.Body)
	switch response.StatusCode {
	case 401:
		if rotation != nil {
			rotation.Refund(key)
			rotation.Retire(key)
		}
		return search.Response{}, search.NewError("tavily rejected the API key (HTTP 401)", false)
	case 432, 433, 434:
		if rotation != nil {
			rotation.Refund(key)
			rotation.Retire(key)
		}
		return search.Response{}, search.NewError(
			fmt.Sprintf("tavily plan limit reached (HTTP %d)", response.StatusCode), true)
	case 429:
		if rotation != nil {
			rotation.Refund(key)
		}
		return search.Response{}, search.NewError("tavily rate limit (HTTP 429)", true)
	case 400, 422:
		if rotation != nil {
			rotation.Refund(key)
		}
		return search.Response{}, search.NewError(
			fmt.Sprintf("tavily rejected the request (HTTP %d): %s", response.StatusCode, firstLineDetail(string(responseBody))), false)
	}
	if response.StatusCode >= 400 {
		if rotation != nil {
			rotation.Refund(key)
		}
		return search.Response{}, search.NewError(
			fmt.Sprintf("tavily upstream HTTP %d", response.StatusCode), true)
	}

	var payloadAny any
	if err := json.Unmarshal(responseBody, &payloadAny); err != nil {
		return search.Response{}, search.NewError("tavily returned a non-JSON body", false)
	}
	payload, ok := payloadAny.(map[string]any)
	if !ok {
		return search.Response{}, search.NewError("tavily returned an unexpected body", false)
	}
	if rotation != nil {
		if charged := creditsOf(payload); charged >= 0 {
			rotation.Settle(key, charged)
		}
	}

	results := []search.ResultItem{}
	seenURLs := map[string]bool{}
	perSite := map[string]int{}
	rows := rowsOf(payload)
	if len(rows) > search.MaxSources {
		rows = rows[:search.MaxSources]
	}
	for _, row := range rows {
		rawURL := ""
		if value, ok := row["url"]; ok && value != nil {
			rawURL = strings.TrimSpace(pyStr(value))
		}
		if rawURL == "" {
			continue
		}
		canonical := canonicalURL(rawURL)
		if seenURLs[canonical] {
			continue
		}
		site := siteOf(rawURL)
		if site != "" && perSite[site] >= MaxHitsPerSite {
			continue
		}
		seenURLs[canonical] = true
		if site != "" {
			perSite[site]++
		}
		title := ""
		if value, ok := row["title"]; ok && value != nil {
			title = strings.TrimSpace(pyStr(value))
		}
		if title == "" {
			title = rawURL
		}
		var contentText *string
		truncated := false
		if rawContent, ok := row["content"].(string); ok && strings.TrimSpace(rawContent) != "" {
			text, wasTruncated := search.CapContent(rawContent, maxChars)
			contentText = &text
			truncated = wasTruncated
		}
		published := ""
		if value, ok := row["published_date"]; ok && pyTruthy(value) {
			published = strings.TrimSpace(pyStr(value))
		}
		var publishedPtr *string
		if published != "" {
			publishedPtr = &published
		}
		favicon := ""
		if value, ok := row["favicon"]; ok && pyTruthy(value) {
			favicon = strings.TrimSpace(pyStr(value))
		}
		var faviconPtr *string
		if favicon != "" {
			faviconPtr = &favicon
		}
		var sitePtr *string
		if site != "" {
			sitePtr = &site
		}
		results = append(results, search.ResultItem{
			Title:            headRunes(title, search.MaxTitleChars),
			URL:              rawURL,
			Snippet:          contentText,
			Content:          contentText,
			Site:             sitePtr,
			Favicon:          faviconPtr,
			PublishedDate:    publishedPtr,
			Source:           search.StrPtr("tavily"),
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
