// Package qoder — P6 direct-slice addition: build_body, message
// flattening, tool sanitising, model-key routing and the catalogue load
// (legacy providers/qoder_native.py lines 684-1038).
package qoder

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"mime"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/toolchoice"
)

// NON_MODEL_KEYS are catalogue rows that are settings, not models — the
// runtime rejects them with INVALID_MODEL_ID if used as keys.
var NON_MODEL_KEYS = []string{"auto", "ultimate", "fast", "efficient", "smodel", "cmodel"}

// IDE_TEXT_FILE is the cached dynamic text file name.
const IDE_TEXT_FILE = "ide-text.json"

// stringOrValue returns the string form or a fallback (string-or-empty).
func stringOrValue(value any, fallback string) string {
	if text, ok := value.(string); ok && text != "" {
		return text
	}
	return fallback
}

// boolValue folds truthy bool and numeric flags.
func boolValue(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case float64:
		return typed != 0
	case string:
		return typed == "true" || typed == "1"
	}
	return false
}

// intValueDefault reads an int/float, otherwise the fallback.
func intValueDefault(value any, fallback int) int {
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case int:
		return typed
	case int64:
		return int(typed)
	}
	return fallback
}

// toolNameRE is §7.1: identifier-shaped, no dots or spaces.
var toolNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,63}$`)

// LoadCatalog merges the three legacy sources: the shipped snapshot, the
// desktop accounts cache, and the fetched qsvr catalogue — newest wins
// per key. Both dynamic layers only exist when dirData is given.
func LoadCatalog(dirData string) map[string]map[string]any {
	base := map[string]map[string]any{}
	if raw, err := os.ReadFile(CatalogPath()); err == nil {
		var rows []map[string]any
		if json.Unmarshal(raw, &rows) == nil {
			for _, item := range rows {
				if key, ok := item["key"].(string); ok && key != "" {
					base[key] = item
				}
			}
		}
	}
	if dirData != "" {
		root := dirData
		cachePath := filepath.Join(root, "accounts", "models-cache-intl.json")
		if raw, err := os.ReadFile(cachePath); err == nil {
			var cache map[string]any
			if json.Unmarshal(raw, &cache) == nil {
				if models, ok := cache["models"].([]any); ok {
					for _, value := range models {
						item, _ := value.(map[string]any)
						if item == nil {
							continue
						}
						meta, _ := item["meta"].(map[string]any)
						if meta != nil {
							if key, ok := meta["key"].(string); ok && key != "" {
								base[key] = meta
							}
						}
					}
				}
			}
		}
		upstreamPath := filepath.Join(root, "models-upstream.json")
		if raw, err := os.ReadFile(upstreamPath); err == nil {
			var fetched map[string]any
			if json.Unmarshal(raw, &fetched) == nil {
				for key, meta := range ParseUpstreamCatalog(fetched) {
					base[key] = meta
				}
			}
		}
		// Fourth layer, additive only: dynamic IDE text (zh description,
		// promo tags). P6 keeps the merge when the file exists.
		if raw, err := os.ReadFile(filepath.Join(root, IDE_TEXT_FILE)); err == nil {
			var payload map[string]any
			if json.Unmarshal(raw, &payload) == nil {
				base = MergeIDEText(base, ParseIDEText(payload))
			}
		}
	}
	for _, key := range NON_MODEL_KEYS {
		delete(base, key)
	}
	return base
}

// CatalogPath resolves the shipped snapshot (TF_QODER_ASSET_DIR override).
func CatalogPath() string {
	root := os.Getenv("TF_QODER_ASSET_DIR")
	if root == "" {
		root = "_internal/platform-assets"
	}
	if !filepath.IsAbs(root) {
		root = filepath.Join(RepoRoot(), root)
	}
	return filepath.Join(root, "qoder_catalog.json")
}

// BasePromptPath resolves the client request template.
func BasePromptPath() string {
	root := os.Getenv("TF_QODER_ASSET_DIR")
	if root == "" {
		root = "_internal/platform-assets"
	}
	if !filepath.IsAbs(root) {
		root = filepath.Join(RepoRoot(), root)
	}
	return filepath.Join(root, "qoder_baseprompt.json")
}

// RepoRoot walks up to go.mod so a gateway started elsewhere still finds
// the local assets.
func RepoRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		return "."
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "."
		}
		dir = parent
	}
}

// ModelKeyFor resolves a request model name to the upstream key:
// public id (display name), catalogue key, or alias, case-insensitive;
// an unknown name falls back to the default entry. Port of
// model_key_for (model_map.qoder_map.route first, then is_default,
// then the first real model).
func ModelKeyFor(requested string, catalog map[string]map[string]any) string {
	name := strings.ToLower(strings.TrimSpace(requested))
	if name == "" {
		return defaultKey(catalog)
	}
	// qoder_map registers display name first, key as alias second; both
	// case-insensitive. First-writer wins, so iterate the routes in
	// catalogue order by registering both names for every key.
	seen := map[string]string{}
	keys := sortedMapKeys(catalog)
	for _, key := range keys {
		meta := catalog[key]
		display := key
		if value, ok := meta["display_name"].(string); ok && value != "" {
			display = value
		}
		if _, exists := seen[strings.ToLower(display)]; !exists {
			seen[strings.ToLower(display)] = key
		}
		if _, exists := seen[strings.ToLower(key)]; !exists {
			seen[strings.ToLower(key)] = key
		}
	}
	if matched, ok := seen[name]; ok {
		return matched
	}
	return defaultKey(catalog)
}

func defaultKey(catalog map[string]map[string]any) string {
	for _, key := range sortedMapKeys(catalog) {
		if flag, ok := catalog[key]["is_default"].(bool); ok && flag {
			return key
		}
	}
	for _, key := range sortedMapKeys(catalog) {
		return key
	}
	return ""
}

func sortedMapKeys(catalog map[string]map[string]any) []string {
	keys := make([]string, 0, len(catalog))
	for key := range catalog {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// GeneralModelKey matches the legacy ModelKeyFor behaviour exactly: the
// qoder_map routes public display name AND key alias case-insensitively
// with the first-writer winning, then the default, then the first key.
var generalModelKey = ModelKeyFor

// FlattenMessages splits into (system_text, history+current turns). A
// turn that carries images keeps “contents“ (images first, text last)
// with content ""; text-only turns stay a plain string. Tool pairing
// survives: assistant tool_calls and role=tool's tool_call_id/name are
// kept on the wire.
func FlattenMessages(messages []contracts.Message) (string, []map[string]any) {
	systems := []string{}
	turns := []map[string]any{}
	for _, message := range messages {
		role := string(message.Role)
		content := message.Text()
		if role == "system" {
			systems = append(systems, content)
			continue
		}
		turn := map[string]any{"role": role, "content": content}
		if len(message.Images) > 0 {
			turn["content"] = ""
			turn["contents"] = imageParts(message.Images, content)
			turn["response_meta"] = blankMeta()
			turn["reasoning_content_signature"] = ""
		}
		if len(message.ToolCalls) > 0 {
			calls := []map[string]any{}
			for _, call := range message.ToolCalls {
				callType := call.Type
				if callType == "" {
					callType = "function"
				}
				arguments := call.Function.Arguments
				if arguments == "" {
					arguments = "{}"
				}
				calls = append(calls, map[string]any{
					"id":   call.ID,
					"type": callType,
					"function": map[string]any{
						"name":      call.Function.Name,
						"arguments": arguments,
					},
				})
			}
			turn["tool_calls"] = calls
		}
		if message.ToolCallID != "" {
			turn["tool_call_id"] = message.ToolCallID
		}
		if message.Name != "" && role == "tool" {
			turn["name"] = message.Name
		}
		turns = append(turns, turn)
	}
	return strings.Join(systems, "\n\n"), turns
}

// imageParts ports _image_parts: OpenAI-style parts, images first and
// the text last, file: URIs inlined as data URIs.
func imageParts(images []contracts.ImageRef, text string) []map[string]any {
	parts := []map[string]any{}
	for _, image := range images {
		url := image.URL
		if url == "" {
			continue
		}
		if strings.HasPrefix(url, "file:") {
			path, ok := fileURIToPath(url)
			if !ok {
				continue
			}
			suffix := strings.ToLower(filepath.Ext(path))
			mimeType := mime.TypeByExtension(suffix)
			if mimeType == "" {
				continue
			}
			raw, err := os.ReadFile(path)
			if err != nil || len(raw) == 0 {
				continue
			}
			url = "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(raw)
		}
		parts = append(parts, map[string]any{
			"type": "image_url",
			"image_url": map[string]any{
				"url": url,
			},
		})
	}
	if text != "" {
		parts = append(parts, map[string]any{"type": "text", "text": text})
	}
	return parts
}

func fileURIToPath(value string) (string, bool) {
	trimmed := strings.TrimPrefix(strings.TrimPrefix(value, "file:"), "file:///")
	if trimmed == value {
		return "", false
	}
	return strings.ReplaceAll(trimmed, "/", string(filepath.Separator)), true
}

// blankMeta is _blank_meta, verbatim.
func blankMeta() map[string]any {
	return map[string]any{
		"id": "",
		"usage": map[string]any{
			"prompt_tokens":             0,
			"completion_tokens":         0,
			"total_tokens":              0,
			"completion_tokens_details": map[string]any{"reasoning_tokens": 0},
			"prompt_tokens_details":     map[string]any{"cached_tokens": 0},
		},
	}
}

// sanitizeTool ports _sanitize_tool: name must be identifier-shaped;
// parameters must be an object schema (non-object forced to empty);
// strict false. A tool failing the name or object check is dropped.
func sanitizeTool(tool contracts.ToolDefinition) (map[string]any, bool) {
	name := strings.TrimSpace(tool.Function.Name)
	if !toolNameRE.MatchString(name) {
		return nil, false
	}
	parameters := tool.Function.Parameters
	if parameters == nil {
		parameters = map[string]any{}
	}
	if kind, _ := parameters["type"].(string); kind != "object" && kind != "" ||
		!isObjectSchema(parameters) {
		parameters = map[string]any{}
	}
	schema := map[string]any{}
	for key, value := range parameters {
		schema[key] = value
	}
	if _, ok := schema["type"]; !ok {
		schema["type"] = "object"
	}
	if _, ok := schema["properties"]; !ok {
		schema["properties"] = map[string]any{}
	}
	return map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        name,
			"description": tool.Function.Description,
			"parameters":  schema,
			"strict":      false,
		},
	}, true
}

func isObjectSchema(parameters map[string]any) bool {
	kind, _ := parameters["type"].(string)
	return kind == "object" || kind == ""
}

// BuildBody is build_body: canonical -> (upstream body, model_key).
func BuildBody(
	request contracts.CanonicalRequest,
	account CosyAccount,
	catalog map[string]map[string]any,
	template map[string]any,
	messages []contracts.Message,
) (map[string]any, string) {
	if catalog == nil {
		catalog = LoadCatalog("")
	}
	modelKey := ModelKeyFor(request.Model, catalog)
	meta := catalog[modelKey]
	if meta == nil {
		meta = map[string]any{}
	}
	base := deepCopyMap(template)
	if base == nil {
		base = loadTemplate()
	}
	if messages == nil {
		messages = request.Messages
	}
	systemText, turns := FlattenMessages(messages)
	if systemText != "" {
		base["messages"] = []map[string]any{{"role": "system", "content": systemText}}
	} else {
		kept := []map[string]any{}
		if existing, ok := base["messages"].([]map[string]any); ok {
			for _, message := range existing {
				if message["role"] == "system" {
					kept = append(kept, message)
				}
			}
		}
		base["messages"] = kept
	}
	turnsAny := make([]any, len(turns))
	for index, turn := range turns {
		turnsAny[index] = turn
	}
	merged := append(mapAny(base["messages"]), turnsAny...)
	base["messages"] = merged

	latestUser := ""
	for index := len(turns) - 1; index >= 0; index-- {
		turn := turns[index]
		if turn["role"] != "user" {
			continue
		}
		value, _ := turn["content"].(string)
		if value == "" {
			if contents, ok := turn["contents"].([]map[string]any); ok {
				texts := []string{}
				for _, part := range contents {
					text, _ := part["text"].(string)
					texts = append(texts, text)
				}
				value = strings.TrimSpace(strings.Join(texts, " "))
			}
		}
		if value != "" {
			latestUser = value
			break
		}
	}

	requestID := uuidHex()
	base["request_id"] = requestID
	base["request_set_id"] = uuidHex()
	base["chat_record_id"] = requestID
	base["session_id"] = uuidHex()
	base["stream"] = true
	base["stream_options"] = map[string]any{"include_usage": true}
	base["agent_id"] = "agent_common"
	base["aliyun_user_type"] = orDefault(account.UserType, DefaultUserType)

	tools := []map[string]any{}
	if toolchoice.AllowsTools(request.ToolChoice) {
		for _, tool := range request.Tools {
			if cleaned, ok := sanitizeTool(tool); ok {
				tools = append(tools, cleaned)
			}
		}
	}
	base["tools"] = tools
	if len(tools) > 0 {
		base["parallel_tool_calls"] = false
	}

	config, _ := base["model_config"].(map[string]any)
	if config == nil {
		config = map[string]any{}
	}
	config["key"] = modelKey
	config["display_name"] = stringOrValue(meta["display_name"], modelKey)
	config["model"] = ""
	config["format"] = "openai"
	config["is_vl"] = boolValue(meta["is_vl"])
	config["is_reasoning"] = boolValue(meta["is_reasoning"])
	config["api_key"] = ""
	config["url"] = ""
	config["source"] = "system"
	config["max_input_tokens"] = intValueDefault(meta["max_input_tokens"], 180000)
	base["model_config"] = config

	context, _ := base["chat_context"].(map[string]any)
	if context == nil {
		context = map[string]any{}
	}
	textBlock, _ := context["text"].(map[string]any)
	if textBlock == nil {
		textBlock = map[string]any{}
	}
	textBlock["text"] = latestUser
	context["text"] = textBlock
	extra, _ := context["extra"].(map[string]any)
	if extra == nil {
		extra = map[string]any{}
	}
	original, _ := extra["originalContent"].(map[string]any)
	if original == nil {
		original = map[string]any{}
	}
	original["text"] = latestUser
	extra["originalContent"] = original
	extra["modelConfig"] = config
	context["extra"] = extra
	base["chat_context"] = context
	return base, modelKey
}

func loadTemplate() map[string]any {
	raw, err := os.ReadFile(BasePromptPath())
	if err != nil {
		return map[string]any{}
	}
	var template map[string]any
	if json.Unmarshal(raw, &template) != nil {
		return map[string]any{}
	}
	return template
}

func deepCopyMap(source map[string]any) map[string]any {
	if source == nil {
		return nil
	}
	var out map[string]any
	raw, err := json.Marshal(source)
	if err != nil {
		return out
	}
	_ = json.Unmarshal(raw, &out)
	return out
}

func mapAny(value any) []any {
	switch typed := value.(type) {
	case []any:
		return typed
	case []map[string]any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = item
		}
		return out
	}
	return []any{}
}

var _ = bytes.Compare
