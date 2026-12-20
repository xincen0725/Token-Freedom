// Package zcode — P6 direct-slice additions: the transport-side faces
// the wire needs beyond the pure functions: the desktop fingerprint
// headers, the local catalogue meta lookup, and the full request body
// (official system prefix + metadata + tool_choice). Pinned against
// legacy providers/zcode_native.py (_headers/_body/catalog_meta).
package zcode

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/promptkit"
	"github.com/xincen0725/token-freedom/internal/core/toolchoice"
)

// Wire constants from the master report (28_zcode_archive §3.1) and the
// legacy adapter, all taken from working captures.
const (
	Origin       = "https://zcode.z.ai"
	AppVersion   = "4.0.0"
	MESSAGESPath = "/api/v1/zcode-plan/anthropic/v1/messages"
	// DefaultMaxTokens matches the legacy body fallback.
	DefaultMaxTokens = 128_000
)

// Headers rebuilds the desktop client's fingerprint, field for field.
// The upstream's client check makes the official header set necessary;
// a plausible-but-different set is not worth the risk. x-api-key and
// authorization deliberately carry the SAME token — the direct-provider
// style the master report measured (buildOffPeakPlanIdentityHeaders vs
// resolveOffPeakMockUpstream: direct = both headers from codingPlanApiKey).
func Headers(token, deviceMid, session string, codingPlanAPIKey string) map[string]string {
	headers := map[string]string{
		"authorization":        "Bearer " + token,
		"x-api-key":            token,
		"content-type":         "application/json",
		"anthropic-version":    "2023-06-01",
		"user-agent":           "ZCode/" + AppVersion,
		"x-zcode-app-version":  AppVersion,
		"x-platform":           "win32-x64",
		"x-client-language":    "zh-CN",
		"x-client-timezone":    "Asia/Shanghai",
		"x-os-category":        "windows",
		"x-os-version":         "10.0.26100",
		"x-release-channel":    "production",
		"http-referer":         Origin,
		"x-title":              "Z Code@electron",
		"x-zcode-agent":        "glm",
		"x-session-id":         session,
		"x-request-id":         UUIDv4(),
		"x-query-id":           UUID7v(nowMillis()),
		"x-zcode-trace-id":     UUIDv4(),
		"x-zcode-session-type": "main",
		"x-zcode-query-source": "main_turn",
		"x-device-mid":         deviceMid,
	}
	// The off-peak channel authenticates with a second credential minted
	// on the account page; optional, but expected on every turn once set.
	if codingPlanAPIKey != "" {
		headers["X-Coding-Plan-Api-Key"] = codingPlanAPIKey
	}
	return headers
}

func nowMillis() int64 {
	return timeNow().UnixNano() / 1e6
}

// UUIDv4 mints a standard random UUID.
func UUIDv4() string {
	raw := make([]byte, 16)
	_, _ = rand.Read(raw)
	raw[6] = (raw[6] & 0x0F) | 0x40
	raw[8] = (raw[8] & 0x3F) | 0x80
	hexed := hex.EncodeToString(raw)
	return hexed[0:8] + "-" + hexed[8:12] + "-" + hexed[12:16] + "-" +
		hexed[16:20] + "-" + hexed[20:32]
}

// UUID7v is the legacy _uuid7: 48-bit millisecond prefix, v4 tail
// (byte 6 high nibble 0x7, byte 8 variant 0x8).
func UUID7v(millis int64) string {
	raw := make([]byte, 16)
	for index := 5; index >= 0; index-- {
		raw[index] = byte(millis & 0xFF)
		millis >>= 8
	}
	tail := make([]byte, 10)
	_, _ = rand.Read(tail)
	copy(raw[6:], tail)
	raw[6] = (raw[6] & 0x0F) | 0x70
	raw[8] = (raw[8] & 0x3F) | 0x80
	hexed := hex.EncodeToString(raw)
	return hexed[0:8] + "-" + hexed[8:12] + "-" + hexed[12:16] + "-" +
		hexed[16:20] + "-" + hexed[20:32]
}

// CatalogEntry is one zcode_catalog.json row.
type CatalogEntry map[string]any

// CatalogMeta resolves one model's catalogue row, keyed by id or
// display_name, case-insensitively (legacy catalog_meta).
func CatalogMeta(model string, catalog []CatalogEntry) CatalogEntry {
	probe := lowercase(trimSpace(model))
	for _, row := range catalog {
		if lowercase(stringOf(row["key"])) == probe {
			return row
		}
		if lowercase(stringOf(row["display_name"])) == probe {
			return row
		}
	}
	return nil
}

// UpstreamModelName returns the catalogue spelling for the model — the
// ledger records what the catalogue calls it.
func UpstreamModelName(model string, catalog []CatalogEntry) string {
	if meta := CatalogMeta(model, catalog); meta != nil {
		if key := stringOf(meta["key"]); key != "" {
			return key
		}
	}
	if model == "" {
		return ""
	}
	return model
}

// BuildBody maps a canonical request onto the Anthropic Messages body
// the upstream expects: official system prefix (three blocks, no fourth
// accepted), user_id metadata carrying device/session, tools when
// allowed, effort per thinking tier, sampling fields.
func BuildBody(
	request contracts.CanonicalRequest,
	sections []promptkit.PromptSection,
	prefixSource string,
	catalog []CatalogEntry,
	deviceMid, session string,
	messages []contracts.Message,
) map[string]any {
	if messages == nil {
		messages = request.Messages
	}
	anthropicMessages, systemText := ToAnthropicMessages(messages)
	meta := CatalogMeta(request.Model, catalog)
	model := UpstreamModelName(request.Model, catalog)
	maxTokens := request.MaxTokens
	if maxTokens == 0 {
		maxTokens = DefaultMaxTokens
	}
	if ceiling := intValue(metaValue(meta, "max_output_tokens")); ceiling > 0 && maxTokens > ceiling {
		maxTokens = ceiling
	}
	// The system blocks: official prefix + caller system text merged into
	// the last block (a fourth block is rejected upstream). The legacy
	// path uses prompt_kit defaults: joiner "\n", dynamic lead "\n\n".
	systemBlocks := promptkit.BuildSystemBlocks(
		sections, systemText, prefixSource,
		map[string]any{"type": "ephemeral"}, "\n", "\n\n",
	)
	body := map[string]any{
		"model":      model,
		"max_tokens": maxTokens,
		"stream":     true,
		"system":     systemBlocks,
		"messages":   anthropicMessages,
		"metadata": map[string]any{
			"user_id": CompactJSON(map[string]any{
				"device_id":    deviceMid,
				"account_uuid": "",
				"session_id":   session,
			}),
		},
	}
	if toolchoice.AllowsTools(request.ToolChoice) {
		tools := ToAnthropicTools(request.Tools)
		if len(tools) > 0 {
			body["tools"] = tools
			if picked := toolchoice.Anthropic(request.ToolChoice); picked != nil {
				body["tool_choice"] = picked
			}
		}
	}
	for key, value := range ThinkingFields(request.Thinking) {
		body[key] = value
	}
	if request.Temperature != nil {
		body["temperature"] = *request.Temperature
	}
	if request.TopP != nil {
		body["top_p"] = *request.TopP
	}
	if len(request.Stop) > 0 {
		body["stop_sequences"] = request.Stop
	}
	return body
}

// CompactJSON mirrors json.dumps(separators=(",", ":")) — the compact
// form the metadata's user_id field requires.
func CompactJSON(value map[string]any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

func metaValue(entry CatalogEntry, key string) any {
	if entry == nil {
		return nil
	}
	return entry[key]
}

// LoadRepoReads the local prompt/catalog assets from disk — the same
// files the legacy adapter ships (zcode_system.json / zcode_catalog.json),
// local-only in this repo.
func LoadSystemSections(path string) ([]promptkit.PromptSection, string, error) {
	var payload map[string]any
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, "", err
	}
	sections := promptkit.LoadSections(payload)
	if len(sections) == 0 {
		return nil, "", fmt.Errorf("%s has no sections", path)
	}
	prefixSource := ""
	if value, ok := payload["prefix_source"].(string); ok {
		prefixSource = value
	}
	return sections, prefixSource, nil
}

// LoadCatalog reads the local zcode_catalog.json rows.
func LoadCatalog(path string) ([]CatalogEntry, error) {
	var rows []CatalogEntry
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}
