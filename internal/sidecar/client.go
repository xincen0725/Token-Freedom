// Package sidecar: the gateway client itself (legacy providers/client.py
// SidecarClient.stream / _stream_response / _http_error / health /
// _summary_ask / _apply_switches, minus the summariser-port and the
// balance-API wiring, which land with the P3 wiring phase).
package sidecar

import (
	"encoding/json"
	"fmt"
	"log"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/classify"
	"github.com/xincen0725/token-freedom/internal/core/compaction"
	"github.com/xincen0725/token-freedom/internal/core/compactionguard"
	"github.com/xincen0725/token-freedom/internal/core/compactionreport"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/ctxtrim"
	"github.com/xincen0725/token-freedom/internal/core/events"
	"github.com/xincen0725/token-freedom/internal/core/keypool"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
)

// MaxShortWaits is how many short waits one request may absorb. Mirrors
// events.MaxShortWaits so the loop reads it without the long import path.
const MaxShortWaits = events.MaxShortWaits

// Summariser performs the one summary turn; nil leaves summary-mode
// compaction disabled (the history goes out unchanged, matching the legacy
// "no summariser supplied" answer).
type Summariser func(rows []map[string]any) (string, error)

// PoolAdapter makes *keypool.KeyPool satisfy the sidecar pool interface.
// Release needs the reservation's Stamp to find the sent record, so the
// adapter remembers the stamp it saw when the slot was granted. Pointer
// receivers so the remembered stamps live on one copy.
type PoolAdapter struct {
	Pool *keypool.KeyPool
	mu   sync.Mutex
	last map[int]float64
}

func (a *PoolAdapter) Acquire(now *float64) (int, *float64, bool) {
	reservation, wait, ok := a.Pool.Acquire(now)
	if ok {
		a.mu.Lock()
		if a.last == nil {
			a.last = map[int]float64{}
		}
		a.last[reservation.Lane] = reservation.Stamp
		a.mu.Unlock()
	}
	return reservation.Lane, wait, ok
}
func (a *PoolAdapter) Release(lane int) {
	a.mu.Lock()
	stamp, found := a.last[lane]
	if found {
		delete(a.last, lane)
	}
	a.mu.Unlock()
	if !found {
		return
	}
	a.Pool.Release(keypool.Reservation{Lane: lane, Stamp: stamp})
}
func (a *PoolAdapter) NoteQuota(lane int, headers map[string]string) {
	a.Pool.NoteQuota(keypool.Reservation{Lane: lane}, headers)
}
func (a *PoolAdapter) Penalize(lane int, reason string, seconds *float64, detail string) {
	a.Pool.Penalize(keypool.Reservation{Lane: lane}, reason, seconds, detail)
}
func (a *PoolAdapter) NoteSuccess()                  { a.Pool.NoteSuccess() }
func (a *PoolAdapter) NoteFailure(now *float64) bool { return a.Pool.NoteFailure(now) }
func (a *PoolAdapter) CoolingSummary() string        { return a.Pool.CoolingSummary() }
func (a *PoolAdapter) Len() int                      { return a.Pool.Len() }
func (a *PoolAdapter) KeyAt(index int) string        { return a.Pool.KeyAt(index) }
func (a *PoolAdapter) CooldownSeconds() float64      { return a.Pool.CooldownSeconds() }
func (a *PoolAdapter) SetQuotaReading(lane int, remaining, resetAt *float64, unit, label string, limit *float64) bool {
	return a.Pool.SetQuotaReading(lane, remaining, resetAt, unit, label, limit)
}

// Client is the OpenAI-compatible sidecar forwarder.
type Client struct {
	Config   Config
	Pool     KeyPool
	HTTP     Transport
	Settings *RuntimeSettings
	// SettingsSource, when set, re-reads the operator switches on every
	// request: the console flips are effective on the *next* request, not
	// only at construction.
	SettingsSource func() RuntimeSettings
	// Balances feeds the provider's cached balance readings; nil disables
	// the parking path (a route without a balance API).
	Balances BalanceReader
	// ArchiveDir is the pre-compaction snapshot root (legacy
	// storage.data_dir/tool_archive); empty disables snapshot writing.
	ArchiveDir string
	// Compaction is the summariser-turn suppression scope. A caller serving
	// one request at a time (or one scope per in-flight request) sets it so
	// the summariser's inner turn cannot compact again; nil uses a throwaway
	// scope, which is safe because the built-in summariser is a plain
	// non-streaming call that never re-enters Stream.
	Compaction *compactionguard.Scope
	// Sleep and NowUnix are injectable for tests.
	Sleep   func(time.Duration)
	NowUnix func() float64
}

// New builds the client over cfg, with the lane settings folded into the
// key pool exactly as the legacy constructor did.
func New(cfg Config, keys []string, transport Transport, settings *RuntimeSettings, statePath string) *Client {
	lanes := map[string]*keypool.KeyLane{}
	for text, spec := range cfg.KeySettings {
		if text == "" {
			continue
		}
		rpm := cfg.MaxRPM
		if spec.RPM > 0 {
			rpm = spec.RPM
		}
		enabled := true
		if spec.Enabled != nil {
			enabled = *spec.Enabled
		}
		lanes[text] = &keypool.KeyLane{Key: text, RPM: rpm, Enabled: enabled, EgressID: spec.EgressID}
	}
	pool := keypool.NewKeyPool(keys, cfg.MaxRPM, nil, keypool.DefaultCooldownSeconds, lanes, statePath)
	return &Client{
		Config:   cfg,
		Pool:     &PoolAdapter{Pool: pool},
		HTTP:     transport,
		Settings: settings,
		Sleep:    time.Sleep,
		NowUnix:  keypool.UnixNow,
	}
}

// ChatURL is the upstream chat completions endpoint.
func (c *Client) ChatURL() string { return events.JoinURL(c.Config.BaseURL, "/chat/completions") }

// ChatHeaders is the fixed credential header set for one lane.
func (c *Client) ChatHeaders(key string) map[string]string {
	headers := map[string]string{"content-type": "application/json"}
	if key != "" {
		headers["authorization"] = "Bearer " + key
	}
	return headers
}

// Health probes the sidecar's own health endpoint. An external (runtime)
// route is never probed: there is no sidecar process to probe.
func (c *Client) Health() ProviderHealth {
	if c.Config.Origin == "runtime" {
		return ProviderHealth{ProviderID: c.Config.ID, OK: true}
	}
	path := c.Config.HealthPath
	if path == "" {
		path = "/health"
	}
	started := c.NowUnix()
	response, err := c.HTTP.Do("GET", events.OriginURL(c.Config.BaseURL)+path, c.ChatHeaders(""), nil)
	if err != nil {
		name := fmt.Sprintf("%T", err)
		return ProviderHealth{
			ProviderID: c.Config.ID, OK: false,
			Error: fmt.Sprintf("%s: %v", name, err),
		}
	}
	return ProviderHealth{
		ProviderID: c.Config.ID,
		OK:         HealthStatus(response.StatusCode),
		StatusCode: response.StatusCode,
		LatencyMS:  int((c.NowUnix() - started) * 1000),
		Error:      firstErrorText(response),
	}
}

func firstErrorText(response *Response) string {
	if response == nil || HealthStatus(response.StatusCode) {
		return ""
	}
	text := shortBody(response.Body)
	if len(text) > 200 {
		text = text[:200]
	}
	return text
}

var modelFieldPattern = regexp.MustCompile(`"model"\s*:\s*"([^"]+)"`)

// shortBody decodes at most 500 bytes of an error body, replacing broken
// UTF-8 the way the legacy decoder did.
func shortBody(raw []byte) string {
	if len(raw) > 500 {
		raw = raw[:500]
	}
	return strings.ToValidUTF8(string(raw), "\uFFFD")
}

// HTTPError classifies one upstream failure and renders the message the
// operator reads; a DEGRADED NVCF function gets the routing hint instead of
// the raw body.
func (c *Client) HTTPError(statusCode int, body []byte, headers map[string]string) *UpstreamError {
	detail := shortBody(body)
	// Raw bytes, not a decoded map: legacy _http_error hands the body
	// text to decide(), which is what lets LooksLikeHTML recognise a
	// gateway HTML page and turns a 4xx page into risk_control.
	decision := classify.Decide(statusCode, body, c.Config.Platform, headers)
	message := fmt.Sprintf("sidecar returned HTTP %d: %s", statusCode, detail)
	if decision.Code == "function_degraded" {
		model := ""
		if match := modelFieldPattern.FindStringSubmatch(detail); match != nil {
			model = match[1]
		}
		where := "该模型在 NVIDIA 托管线路"
		if model != "" {
			where = fmt.Sprintf("模型 %s 在 NVIDIA 托管线路", model)
		}
		hint := "上游 NVIDIA NVCF 函数已持续降级超过 5 分钟，不再重试"
		if decision.Retryable {
			hint = "上游 NVIDIA NVCF 函数处于 DEGRADED（部署降级），与请求内容无关"
		}
		message = fmt.Sprintf(
			"%s不可用：%s。这不是你的请求有问题，也不是本网关故障 —— 同一个模型换平台（如 workbuddy/<模型名>）通常仍可用，或换 nvidia 平台上其他模型（如 nemotron / inkling）。上游原文：%s",
			where, hint, detail,
		)
	}
	return &UpstreamError{
		Status:    decision.HTTPStatus,
		Code:      decision.Code,
		Type:      decision.ErrorType,
		Message:   message,
		Retryable: decision.Retryable,
		Decision:  &decision,
	}
}

// NoteResponse feeds one failed response back into the pool's bookkeeping,
// returning the short wait the response itself asked for, when waiting on
// the same key beats rotating.
func (c *Client) NoteResponse(lane int, statusCode int, headers map[string]string, detail, code string) *float64 {
	if code == "quota_exhausted" {
		seconds := keypool.ResetSeconds(headers)
		if seconds == nil {
			seconds = events.ResetSecondsFromBody([]byte(detail), c.NowUnix)
		}
		if seconds == nil && c.Balances != nil {
			if wait := c.Balances.QuotaWait(c.Config.ID); wait > 0 {
				seconds = &wait
			}
		}
		if seconds == nil {
			fallback := c.Pool.CooldownSeconds()
			seconds = &fallback
		}
		c.Pool.Penalize(lane, "quota", seconds, detail)
		return nil
	}
	if statusCode == 429 {
		wait := events.RetryAfterSeconds(headers)
		if wait != nil && *wait <= events.ShortRetryAfter {
			return wait
		}
		c.Pool.Penalize(lane, "429", nil, detail)
		return nil
	}
	if statusCode == 401 || statusCode == 403 {
		seconds := 300.0
		c.Pool.Penalize(lane, fmt.Sprintf("%d", statusCode), &seconds, detail)
		c.Pool.NoteSuccess()
	}
	return nil
}

// WorthAnotherKey reports whether a different credential could change the
// answer: only credential-scoped refusals are worth another key.
func WorthAnotherKey(statusCode int) bool {
	return statusCode == 401 || statusCode == 403 || statusCode == 429
}

// ApplySwitches runs the operator's switches over the body about to leave:
// tool-name casing and history compression. Truncate mode shortens old
// messages in place; summary mode asks the model for a structured handoff
// note (legacy _apply_switches + guards.compress_history). Without a
// summariser the summary history goes out unchanged.
func (c *Client) ApplySwitches(body map[string]any, spec *ModelSpec, request *contracts.CanonicalRequest, ask Summariser) map[string]any {
	return c.applySwitchesScope(body, spec, request, ask, c.Compaction, nil)
}

// applySwitchesScope is ApplySwitches with the request's own suppression
// scope and report slot threaded in explicitly: Stream owns one of each per
// in-flight request so two concurrent turns never share them (legacy
// contextvars).
func (c *Client) applySwitchesScope(body map[string]any, spec *ModelSpec, request *contracts.CanonicalRequest, ask Summariser, scope *compactionguard.Scope, report *compactionreport.State) map[string]any {
	settings := c.Settings
	if c.SettingsSource != nil {
		snapshot := c.SettingsSource()
		settings = &snapshot
	}
	if settings == nil {
		return body
	}
	if settings.ToolsNameCase == "lower" {
		for _, tool := range toolsSlice(body["tools"]) {
			function := Obj(tool["function"])
			if function == nil {
				continue
			}
			if name, ok := function["name"].(string); ok {
				function["name"] = strings.ToLower(name)
			}
		}
	}
	if !settings.CompressEnabled {
		return body
	}
	rawMessages, ok := body["messages"].([]map[string]any)
	if !ok || len(rawMessages) == 0 {
		return body
	}
	contextWindow := 0
	if spec != nil {
		contextWindow = spec.ContextWindow
	}
	maxOutput := 0
	if request != nil {
		maxOutput = request.MaxTokens
	}
	// The summariser runs a turn through the same client; without the guard
	// that inner request would be summarised again (legacy compaction_guard).
	if scope == nil {
		scope = &compactionguard.Scope{}
	}
	suppressed := scope.Suppressed()
	policy := runtimesettings.PolicyFor(
		settings.CompressMode, settings.CompressTrigger,
		contextWindow, maxOutput, suppressed)
	if enabled, _ := policy["enabled"].(bool); !enabled {
		return body
	}
	budget := intValue(policy["trigger_tokens"])
	if budget <= 0 {
		budget = 140000
	}
	mode := settings.CompressMode
	if mode == "" {
		mode = "summary"
	}
	if mode == "truncate" {
		kept, info := ctxtrim.CompressHistory(rawMessages, budget, ctxtrim.KeepLast, ctxtrim.PerMsgChars, 1.0)
		if triggered, _ := info["triggered"].(bool); triggered {
			body["messages"] = kept
			noteCompaction(report, "truncate", len(rawMessages), len(kept),
				intValue(info["before_tokens_est"]), intValue(info["after_tokens_est"]))
		}
		return body
	}
	if ask == nil {
		// A switch with no way to honour it must say so once, loudly, instead
		// of silently degrading to the behaviour the operator turned off.
		log.Printf("compaction is enabled but no summariser was supplied; history sent unchanged")
		return body
	}
	rows := make([]any, len(rawMessages))
	for index := range rawMessages {
		rows[index] = rawMessages[index]
	}
	kept, info := compaction.SummariseHistory(rows, func(askRows []map[string]any) (string, error) {
		var text string
		var askErr error
		scope.Suppressing(func() {
			text, askErr = ask(askRows)
		})
		return text, askErr
	}, compaction.SummariseOptions{
		BudgetTokens: budget,
		KeepLast:     compaction.KeepLast,
		TriggerRatio: 1.0,
		SnapshotDir:  c.ArchiveDir,
	})
	if triggered, _ := info["triggered"].(bool); triggered {
		messages := make([]map[string]any, 0, len(kept))
		for _, row := range kept {
			if object, isObject := row.(map[string]any); isObject {
				messages = append(messages, object)
			}
		}
		body["messages"] = messages
		noteCompaction(report, "summary", len(rawMessages), len(messages),
			intValue(info["before_tokens_est"]), intValue(info["after_tokens_est"]))
	}
	return body
}

// resetCompactionReport clears the request's report slot (nil = the
// process-level one).
func resetCompactionReport(report *compactionreport.State) {
	if report != nil {
		report.Reset()
		return
	}
	compactionreport.Reset()
}

// noteCompaction records what one tier did into the request's report slot
// (nil = the process-level one).
func noteCompaction(report *compactionreport.State, tier string, messagesBefore, messagesAfter, tokensBefore, tokensAfter int) {
	if report != nil {
		report.Note(tier, messagesBefore, messagesAfter, tokensBefore, tokensAfter)
		return
	}
	compactionreport.Note(tier, messagesBefore, messagesAfter, tokensBefore, tokensAfter)
}

// summaryAsk builds the summariser the summary compaction mode runs: one
// plain non-streaming upstream call on the same model and key pool
// (legacy _summary_ask).
func (c *Client) summaryAsk(model string) Summariser {
	return func(rows []map[string]any) (string, error) {
		return c.Summarise(rows, model)
	}
}

func toolsSlice(value any) []map[string]any {
	switch raw := value.(type) {
	case []any:
		out := make([]map[string]any, 0, len(raw))
		for _, item := range raw {
			if tool, ok := item.(map[string]any); ok {
				out = append(out, tool)
			}
		}
		return out
	case []map[string]any:
		return raw
	}
	return nil
}

func intValue(value any) int {
	switch typed := value.(type) {
	case int:
		return typed
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	}
	return 0
}

// Stream forwards one canonical request and emits the translated event
// stream. Retrying happens only before the first event reaches the caller.
func (c *Client) Stream(request contracts.CanonicalRequest, emit func(contracts.CanonicalEvent) error) *UpstreamError {
	return c.streamWithReport(request, emit, nil)
}

// StreamWithReport is Stream with the request's own compaction report slot
// (legacy compaction_report contextvar): concurrent requests never share one
// report. nil falls back to the process-level slot.
func (c *Client) StreamWithReport(request contracts.CanonicalRequest, emit func(contracts.CanonicalEvent) error, report *compactionreport.State) *UpstreamError {
	return c.streamWithReport(request, emit, report)
}

func (c *Client) streamWithReport(request contracts.CanonicalRequest, emit func(contracts.CanonicalEvent) error, report *compactionreport.State) *UpstreamError {
	// One Stream is one request: clear the previous turn's compaction report
	// before this one's switches run (legacy resets per request in the HTTP
	// middleware).
	resetCompactionReport(report)
	c.parkSpentKeys()
	spec := c.Config.SpecFor(request.Model)
	body := ToOpenAIBody(request, spec)
	body = c.applySwitchesScope(body, spec, &request, c.summaryAsk(request.Model), c.Compaction, report)

	attempts := c.Pool.Len()
	if attempts < 1 {
		attempts = 1
	}
	attempt := 0
	shortWaits := 0
	var lastDetail string
	var lastError *UpstreamError

	for attempt < attempts {
		lane, wait, ok := c.Pool.Acquire(nil)
		if !ok {
			waitSeconds := keypool.WindowSeconds
			if wait != nil {
				waitSeconds = *wait
			}
			// Saturation, not a broken service: 429 with the upstream's own
			// words, exactly the legacy NoCapacity envelope.
			return &UpstreamError{
				Status:  429,
				Code:    "keys_cooling",
				Type:    "rate_limit_error",
				Message: events.NoCapacityMessage(waitSeconds, lastDetail, c.Pool.CoolingSummary()),
			}
		}
		key := c.Pool.KeyAt(lane)
		payload, marshalErr := json.Marshal(body)
		if marshalErr != nil {
			return &UpstreamError{Status: 500, Code: "internal_error", Message: marshalErr.Error()}
		}
		response, transportErr := c.HTTP.Do("POST", c.ChatURL(), c.ChatHeaders(key), payload)
		if transportErr != nil {
			c.Pool.Release(lane)
			lastError = &UpstreamError{
				Status:    504,
				Code:      "upstream_timeout",
				Type:      "upstream_error",
				Message:   fmt.Sprintf("sidecar transport error: %v", transportErr),
				Retryable: true,
				Cause:     transportErr,
			}
			attempt++
			if attempt >= attempts {
				c.Pool.NoteFailure(nil)
				return lastError
			}
			continue
		}
		if response.StatusCode >= 400 {
			c.Pool.NoteQuota(lane, response.Headers)
			apiErr := c.HTTPError(response.StatusCode, response.Body, response.Headers)
			detail := events.UpstreamMessage(response.Body)
			lastDetail = detail
			waitSeconds := c.NoteResponse(lane, response.StatusCode, response.Headers, detail, apiErr.Code)
			if waitSeconds != nil && shortWaits < MaxShortWaits {
				shortWaits++
				c.Sleep(time.Duration(*waitSeconds * float64(time.Second)))
				lastError = apiErr
				continue
			}
			if !WorthAnotherKey(response.StatusCode) {
				return apiErr
			}
			lastError = apiErr
			attempt++
			continue
		}
		c.Pool.NoteSuccess()
		c.Pool.NoteQuota(lane, response.Headers)
		if c.Balances != nil {
			c.Balances.Forget(c.Config.ID)
		}
		if err := c.forwardSSE(response.Body, emit); err != nil {
			return &UpstreamError{Status: 502, Code: "upstream_error", Message: err.Error(), Cause: err}
		}
		return nil
	}
	if lastError != nil {
		return lastError
	}
	return &UpstreamError{Status: 502, Code: "upstream_error", Message: ErrEveryKeyExhausted.Error(), Cause: ErrEveryKeyExhausted}
}

// forwardSSE translates one already-open SSE response body into canonical
// events. The per-line framing mirrors legacy _iter_sse exactly.
func (c *Client) forwardSSE(body []byte, emit func(contracts.CanonicalEvent) error) error {
	finishReason := "stop"
	lines := strings.Split(strings.ReplaceAll(string(body), "\r\n", "\n"), "\n")
	for _, line := range lines {
		line = strings.TrimSuffix(line, "\r")
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(line[5:])
		if data == "[DONE]" {
			done := contracts.CanonicalEvent{Type: contracts.EventTypeDone, FinishReason: finishReason}
			_ = emit(done)
			return nil
		}
		payload := ParseJSON([]byte(data))
		if payload == nil {
			continue
		}
		if rawError, exists := payload["error"]; exists && rawError != nil {
			message := ""
			if errObject := Obj(rawError); errObject != nil {
				message = Str(errObject["message"])
			} else {
				message = fmt.Sprintf("%v", rawError)
			}
			_ = emit(contracts.CanonicalEvent{
				Type:  contracts.EventTypeError,
				Error: &contracts.EventError{Code: "upstream_error", Message: message},
			})
			return nil
		}
		chunkEvents, reason := events.EventsFromChunk(payload)
		for _, event := range chunkEvents {
			_ = emit(event)
		}
		if reason != "" {
			finishReason = reason
		}
	}
	done := contracts.CanonicalEvent{Type: contracts.EventTypeDone, FinishReason: finishReason}
	_ = emit(done)
	return nil
}

// parkSpentKeys feeds cached balance readings into the pool's unified
// quota state once per request, exactly where the legacy stream() did.
func (c *Client) parkSpentKeys() {
	if c.Balances == nil {
		return
	}
	for _, update := range c.Balances.ParkSpentReadings(c.Config.ID, c.Pool.Len()) {
		c.Pool.SetQuotaReading(update.Lane, update.Remaining, update.ResetAt, update.Unit, update.Label, update.Limit)
	}
}

// Summarise performs the one non-streaming call used to write the summary
// note. It uses a key the pool still grants and never one that is cooling.
func (c *Client) Summarise(rows []map[string]any, model string) (string, error) {
	body := map[string]any{
		"model":       model,
		"messages":    rows,
		"stream":      false,
		"max_tokens":  4000,
		"temperature": 0.2,
	}
	lane, _, ok := c.Pool.Acquire(nil)
	if !ok {
		reason := c.Pool.CoolingSummary()
		if reason == "" {
			reason = "all keys cooling"
		}
		return "", fmt.Errorf("summariser skipped: every key is cooling (%s)", reason)
	}
	url := strings.TrimRight(c.Config.BaseURL, "/") + "/chat/completions"
	payload, _ := json.Marshal(body)
	key := c.Pool.KeyAt(lane)
	response, err := c.HTTP.Do("POST", url, c.ChatHeaders(key), payload)
	if err != nil {
		return "", fmt.Errorf("summary call transport error: %w", err)
	}
	if response.StatusCode >= 400 {
		c.Pool.NoteQuota(lane, response.Headers)
		apiErr := c.HTTPError(response.StatusCode, response.Body, response.Headers)
		c.NoteResponse(lane, response.StatusCode, response.Headers, events.UpstreamMessage(response.Body), apiErr.Code)
		bodyText := shortBody(response.Body)
		if len(bodyText) > 200 {
			bodyText = bodyText[:200]
		}
		return "", fmt.Errorf("summary call answered %d: %s", response.StatusCode, bodyText)
	}
	c.Pool.NoteSuccess()
	c.Pool.NoteQuota(lane, response.Headers)
	payloadObj := ParseJSON(response.Body)
	if payloadObj == nil {
		return "", fmt.Errorf("summary call returned no JSON")
	}
	choicesRaw, _ := payloadObj["choices"].([]any)
	if len(choicesRaw) == 0 {
		return "", fmt.Errorf("summary call returned no choices")
	}
	choice := Obj(choicesRaw[0])
	if choice == nil {
		choice = map[string]any{}
	}
	message := Obj(choice["message"])
	text := ""
	if message != nil {
		text = Str(message["content"])
	}
	if strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("summary call returned no text")
	}
	return text, nil
}
