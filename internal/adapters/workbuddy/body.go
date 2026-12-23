// Package workbuddy — P8 body-builder slice: assembling the upstream chat
// body (legacy providers/workbuddy_native.py _body lines 2883-3077).
//
// The order of the repairs matters and is the one the legacy code documents:
// images refused before building; sanitise third-party intros; merge split
// tool declarations; move early results; repack blocks; repair pairing;
// fill empty text; clean arguments; backfill/mirror reasoning; operator
// prompt; ensure a leading system row; rescue stage; compaction; repair
// again; context pre-check; then the plain fields.
package workbuddy

import (
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/ctxtrim"
	"github.com/xincen0725/token-freedom/internal/core/prompt"
	"github.com/xincen0725/token-freedom/internal/core/toolchoice"
)

// BodyOptions are the per-request inputs the body builder reads.
type BodyOptions struct {
	// Realm is "intl" or "cn"; used only by callers that look up entries.
	Realm string
	// Stage is the rescue stage ("" for the original attempt).
	Stage string
	// Prompt is the operator prompt; PromptMode its mode.
	Prompt     string
	PromptMode string
	// CatalogEntry is the /v3/config row for the requested model, when the
	// caller has one: supplies context_window and max_output_tokens.
	CatalogEntry map[string]any
	// Compress is the optional compaction hook run after the leading system
	// row and rescue stage are settled; nil leaves the history untouched.
	Compress func(messages []any, contextWindow, maxOutputTokens int) []any
	// Now is unused today but kept so the signature matches the legacy
	// ordering point (compaction asks).
	Now float64
}

// BodyError is a refusal the body builder raises before spending a round
// trip (legacy InvalidRequest envelopes: image_*, context_too_long,
// unsupported_tool_choice).
type BodyError struct {
	Code    string
	Message string
	Status  int
}

func (e *BodyError) Error() string { return e.Message }

// BuildBody ports _body: the upstream chat body for one canonical request
// on one attempt.
//
// checkImages refuses images the model cannot see before building the body:
// the catalogue advertises supportsImages for models the client itself treats
// as text-only, so trusting the catalogue here would forward bytes that get
// silently ignored upstream.
func BuildBody(request contracts.CanonicalRequest, opts BodyOptions) (map[string]any, error) {
	if err := CheckImages(request.Messages, request.Model); err != nil {
		if imageErr, ok := err.(*ImageError); ok {
			return nil, &BodyError{Code: imageErr.Code, Message: imageErr.Message, Status: 400}
		}
		return nil, err
	}
	rows := []any{}
	for _, row := range ToOpenAIMessages(request.Messages) {
		rows = append(rows, row)
	}
	// Strip third-party client self-descriptions before the upstream sees
	// them: the channel check matches "identity sentence + brand", and a
	// system prompt pasted from another CLI trips it (400 / 11-128).
	rows, _ = SanitizeMessages(rows)
	// Broken tool pairing rejects the whole conversation upstream (400 /
	// 11148), so repair it before sending rather than after the failure.
	// Order matters: merge split declarations first so the later passes see
	// one complete batch, then move misplaced results behind it.
	rows, _ = MergeAdjacentToolCalls(rows)
	rows, _ = ReorderEarlyToolResults(rows)
	rows, _ = RepackToolResultBlocks(rows)
	rows, _ = Repair(rows)
	// An empty text part is a hard 400 / 11151 whichever side produced it,
	// and it has to run after the pairing repair because that can move a
	// string body into a different message.
	GuardEmptyText(rows)
	// deepseek-family models need the field to exist on every assistant row
	// once thinking is on; an absent one comes back 400.
	CleanToolArguments(rows)
	BackfillReasoning(rows, request.Model, request.Thinking)
	MirrorReasoning(rows, request.Model)
	// Operator-level prompt (settings → 全局提示词). Applied after the
	// fingerprint scrub so an operator who wants to replace a client prompt
	// gets the last word.
	if opts.PromptMode != "" || opts.Prompt != "" {
		rows, _ = prompt.ApplyPrompt(rows, opts.Prompt, opts.PromptMode)
	}
	// Hard requirement, measured: the upstream answers 400 / 11128 when the
	// first message is not a system prompt. Only the role matters.
	firstIsSystem := false
	if len(rows) > 0 {
		if first, ok := rows[0].(map[string]any); ok && first["role"] == "system" {
			firstIsSystem = true
		}
	}
	if !firstIsSystem {
		rows = append([]any{map[string]any{"role": "system", "content": DefaultSystemPrompt}}, rows...)
	}
	if opts.Stage != "" {
		// Rescue variants rewrite only the system prompt; user text and tool
		// results are untouched by design.
		rows = BuildStage(rows, opts.Stage)
	}
	contextWindow := 0
	if value, ok := opts.CatalogEntry["context_window"].(float64); ok {
		contextWindow = int(value)
	}
	if opts.Compress != nil {
		rows = opts.Compress(rows, contextWindow, request.MaxTokens)
	}
	// Compaction rewrites the history after the repair above, so it can hand
	// back a transcript whose tool pairing is broken again — and a single
	// orphan rejects the whole request (400 / 11133). Repair is repeated here
	// rather than trusted to the caller's ordering.
	rows, _ = Repair(rows)
	// Reject a prompt that certainly overflows before spending a round trip:
	// the upstream answers 11115 with no useful numbers, while this error
	// names the limit and the estimate.
	if contextWindow > 0 {
		chars := 0
		for _, row := range rows {
			if object, ok := row.(map[string]any); ok {
				if content, isString := object["content"].(string); isString {
					chars += len(content)
				}
			}
		}
		if chars > contextWindow/2 {
			estimate := estimateRows(rows)
			if estimate > contextWindow {
				return nil, &BodyError{
					Code: "context_too_long",
					Message: "输入约 " + itoaW(estimate) + " tokens，超过 " + request.Model + " 的 " +
						itoaW(contextWindow) + " tokens 上限；请压缩历史或换用更大上下文的模型",
					Status: 400,
				}
			}
		}
	}
	body := map[string]any{
		"model":    request.Model,
		"messages": rows,
		"stream":   true,
		// The client never sees this; it only makes the upstream report usage
		// on the final chunk, which the ledger needs.
		"stream_options": map[string]any{"include_usage": true},
	}
	maxTokens := request.MaxTokens
	if maxTokens == 0 {
		if value, ok := opts.CatalogEntry["max_output_tokens"].(float64); ok && value > 0 {
			// The upstream default is small on several models and truncates an
			// agent turn silently; the catalogue's cap is what the desktop
			// client sends.
			maxTokens = int(value)
		}
	}
	if maxTokens != 0 {
		// GPT-family upstreams reject max_output_tokens < 16 with 400
		// integer_below_min_value; probes ask for 1.
		if strings.HasPrefix(BareModelName(request.Model), "gpt-") && maxTokens < 16 {
			maxTokens = 16
		}
		body["max_tokens"] = maxTokens
	}
	if request.Temperature != nil {
		body["temperature"] = *request.Temperature
	}
	if request.TopP != nil {
		body["top_p"] = *request.TopP
	}
	// The upstream declares stop as []string; a bare string is a 400 / 11101
	// there even though OpenAI allows it. The parser already normalises to a
	// list, so only empty values need dropping.
	if len(request.Stop) > 0 {
		stops := []string{}
		for _, item := range request.Stop {
			if item != "" {
				stops = append(stops, item)
			}
		}
		if len(stops) > 0 {
			body["stop"] = stops
		}
	}
	// Thinking is per-model on this upstream: an undeclared level is a 400,
	// and a model that cannot stop thinking refuses the opt-out the same way.
	// Only a level the client actually sent is forwarded.
	for key, value := range ThinkingFields(request.Model, request.Thinking, request.Metadata.ReasoningRequested) {
		body[key] = value
	}
	if len(request.Tools) > 0 {
		rawTools := []any{}
		for _, tool := range request.Tools {
			rawTools = append(rawTools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name": tool.Function.Name, "description": tool.Function.Description,
					"parameters": tool.Function.Parameters,
				},
			})
		}
		cleaned, _ := CleanToolSchemas(rawTools)
		filtered, _ := FilterToolNames(cleaned)
		// This upstream accepts tool_choice: "none" but still calls a tool,
		// so "none" is honoured by removing the tool table itself.
		if toolList, ok := filtered.([]any); ok && len(toolList) > 0 && toolchoice.AllowsTools(request.ToolChoice) {
			body["tools"] = toolList
			if request.ParallelToolCalls != nil {
				body["parallel_tool_calls"] = *request.ParallelToolCalls
			}
			// tool_choice is only meaningful next to a tools array; sending it
			// alone is a 400 on this upstream.
			if request.ToolChoice != nil {
				body["tool_choice"] = request.ToolChoice
			}
		}
	}
	if len(request.ResponseFormat) > 0 {
		body["response_format"] = request.ResponseFormat
	}
	return body, nil
}

// estimateRows is ctxtrim.EstimateMessages over the loose row slice: the
// legacy context guard and the compressor share one estimator so they cannot
// drift apart.
func estimateRows(rows []any) int {
	typed := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if object, ok := row.(map[string]any); ok {
			typed = append(typed, object)
		}
	}
	return ctxtrim.EstimateMessages(typed)
}
