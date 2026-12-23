// Package workbuddy — P8 catalogue slice: the live model catalogue
// (legacy providers/workbuddy_catalog.py plus the native wrappers
// catalog_entries / catalog_entry / model_is_free / list_models, lines
// 866-960 and 3616-3680).
//
// The desktop client reads GET /v3/config for everything the model picker
// shows: ids, display names, context window, output cap, credit multiplier,
// promotion windows, reasoning levels and which tier may use a model. The
// gateway parses the same document, caches it for six hours next to the
// account store, and falls back to the shipped snapshot on a cold start.
//
// Free/paid twins fold into one listed row using the vendor's own
// ModelRateLimitCap pairing: the free id is advertised, the paid id still
// resolves for callers that already name it.
package workbuddy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// CatalogConfigPath is the upstream document the desktop client reads.
const CatalogConfigPath = "/v3/config"

// CatalogTTLSeconds is how long a fetched catalogue is trusted.
const CatalogTTLSeconds = 6 * 3600

// CatalogAssetEnv overrides the shipped snapshot's file path (local-only
// asset, never in the public repo).
const CatalogAssetEnv = "TF_WORKBUDDY_CATALOG_ASSET"

// Accounts dir environment names: the Go name wins, the legacy Python name
// is honoured so an existing deployment keeps its store.
const (
	AccountsDirEnv       = "TF_WORKBUDDY_ACCOUNTS"
	LegacyAccountsDirEnv = "APIHUB_WORKBUDDY_ACCOUNTS"
	DefaultAccountsDir   = "data/workbuddy/accounts"
)

// NonModelIDs are catalogue ids that are routing aliases, not models: the
// client's picker offers them, but they resolve to a family and the runtime
// answers them with an invalid-model error.
var NonModelIDs = map[string]bool{"auto": true, "max-model": true, "quick-answer": true}

var mediaTags = map[string]bool{
	"text-to-image": true, "image-to-image": true,
	"text-to-video": true, "image-to-video": true,
}

var factorRE = regexp.MustCompile(`x([0-9.]+)`)

// HTTPDoer is the HTTP seam for one catalogue fetch.
type HTTPDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

// AccountsDir resolves the workbuddy account store: TF_WORKBUDDY_ACCOUNTS,
// else APIHUB_WORKBUDDY_ACCOUNTS, else data/workbuddy/accounts.
func AccountsDir() string {
	if dir := os.Getenv(AccountsDirEnv); dir != "" {
		return dir
	}
	if dir := os.Getenv(LegacyAccountsDirEnv); dir != "" {
		return dir
	}
	return DefaultAccountsDir
}

// CatalogCacheFile is the fetched catalogue's path: a sibling of the
// accounts directory named catalog-{realm}.json.
func CatalogCacheFile(realm string) string {
	if realm == "" {
		realm = "intl"
	}
	return filepath.Join(filepath.Dir(AccountsDir()), "catalog-"+realm+".json")
}

// CatalogAssetPath resolves the shipped snapshot: TF_WORKBUDDY_CATALOG_ASSET,
// else _internal/platform-assets/workbuddy_catalog.json under the repo root.
func CatalogAssetPath() string {
	if path := os.Getenv(CatalogAssetEnv); path != "" {
		return path
	}
	return filepath.Join(repoRootW(), "_internal", "platform-assets", "workbuddy_catalog.json")
}

func repoRootW() string {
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

// FactorFromCredits ports _factor: the multiplier off the vendor's own
// spelling (credits: "x0.11"); nil when the string carries no x-number.
func FactorFromCredits(raw any) *float64 {
	text := ""
	if raw != nil {
		text = pyStr(raw)
	}
	match := factorRE.FindStringSubmatch(text)
	if match == nil {
		return nil
	}
	value, err := strconv.ParseFloat(match[1], 64)
	if err != nil {
		return nil
	}
	return &value
}

// pyStr is Python str() for the JSON scalar shapes credits arrives in.
func pyStr(raw any) string {
	switch typed := raw.(type) {
	case string:
		return typed
	case bool:
		if typed {
			return "True"
		}
		return "False"
	case float64:
		return strconv.FormatFloat(typed, 'g', -1, 64)
	case int:
		return strconv.Itoa(typed)
	}
	return ""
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
	case int:
		return typed != 0
	case []any:
		return len(typed) > 0
	case map[string]any:
		return len(typed) > 0
	}
	return true
}

func pyOr(values ...any) any {
	for _, value := range values {
		if pyTruthy(value) {
			return value
		}
	}
	return nil
}

func mapOf(value any) map[string]any {
	object, _ := value.(map[string]any)
	return object
}

func listOf(value any) []any {
	list, _ := value.([]any)
	return list
}

// parseISODate mirrors datetime.fromisoformat for the shapes the config
// carries. Naive timestamps are read as UTC.
func parseISODate(text string) (time.Time, bool) {
	text = strings.TrimSpace(text)
	for _, layout := range []string{
		time.RFC3339Nano,
		"2006-01-02T15:04:05.999999",
		"2006-01-02 15:04:05",
		"2006-01-02",
	} {
		if parsed, err := time.Parse(layout, text); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}

// promoFor ports _promo_for: the first promotion that names model_id,
// active when its window (when declared) holds at now.
func promoFor(modelID string, promos []any, now time.Time) map[string]any {
	for _, item := range promos {
		promo := mapOf(item)
		if promo == nil {
			continue
		}
		if !containsAny(promo["modelIds"], modelID) {
			continue
		}
		schedule := mapOf(promo["schedule"])
		start, _ := schedule["validFrom"].(string)
		end, _ := schedule["validUntil"].(string)
		active := true
		if start != "" {
			if parsed, ok := parseISODate(start); ok {
				active = active && !now.Before(parsed)
			}
		}
		if end != "" {
			if parsed, ok := parseISODate(end); ok {
				active = active && now.Before(parsed)
			}
		}
		badge := mapOf(promo["badge"])
		discount := mapOf(promo["discount"])
		var nilIfMissing = func(object map[string]any, key string) any {
			if object == nil {
				return nil
			}
			return object[key]
		}
		return map[string]any{
			"id":          promo["id"],
			"label":       nilIfMissing(badge, "label"),
			"color":       nilIfMissing(badge, "color"),
			"factor":      nilIfMissing(discount, "factor"),
			"valid_from":  nilOrValue(start),
			"valid_until": nilOrValue(end),
			"active":      active,
		}
	}
	return nil
}

func nilOrValue(text string) any {
	if text == "" {
		return nil
	}
	return text
}

func containsAny(raw any, wanted string) bool {
	for _, item := range listOf(raw) {
		if text, ok := item.(string); ok && text == wanted {
			return true
		}
	}
	return false
}

// ParseConfig ports parse_config: the /v3/config document (or its data
// object) to catalogue rows.
func ParseConfig(payload any, now time.Time) []map[string]any {
	if now.IsZero() {
		now = time.Now()
	}
	root := mapOf(payload)
	if root == nil {
		return []map[string]any{}
	}
	data := root
	if wrapped := mapOf(root["data"]); wrapped != nil {
		data = wrapped
	}
	models, ok := data["models"].([]any)
	if !ok {
		return []map[string]any{}
	}
	promos := listOf(data["modelPromotions"])
	tiers := listOf(data["modelTiers"])
	var caps []any
	if features := mapOf(data["productFeaturesConfig"]); features != nil {
		if limitCap := mapOf(features["ModelRateLimitCap"]); limitCap != nil {
			caps = listOf(limitCap["lines"])
		}
	}

	subscription := map[string]bool{}
	tierLabel := ""
	for _, item := range tiers {
		tier := mapOf(item)
		if tier == nil || tier["accessMode"] != "paywall" {
			continue
		}
		for _, id := range listOf(tier["modelIds"]) {
			if text, isText := id.(string); isText {
				subscription[text] = true
			}
		}
		if label, isText := mapOf(tier["badge"])["label"].(string); isText && label != "" {
			tierLabel = label
		} else {
			tierLabel = "Pro Only"
		}
	}

	pairs := map[string]string{}
	for _, item := range caps {
		line := mapOf(item)
		if line == nil {
			continue
		}
		free, _ := line["freeId"].(string)
		paid, _ := line["paidId"].(string)
		if free != "" && paid != "" {
			pairs[paid] = free
		}
	}

	rows := []map[string]any{}
	seen := map[string]bool{}
	for _, item := range models {
		model := mapOf(item)
		if model == nil {
			continue
		}
		modelID := ""
		if value, isString := model["id"].(string); isString {
			modelID = value
		}
		if modelID == "" || seen[modelID] {
			continue
		}
		media := false
		for _, tag := range listOf(model["tags"]) {
			if text, isText := tag.(string); isText && mediaTags[text] {
				media = true
			}
		}
		if media {
			continue
		}
		seen[modelID] = true
		reasoning := mapOf(model["reasoning"])
		base := FactorFromCredits(model["credits"])
		promo := promoFor(modelID, promos, now)
		effective := base
		if promo != nil && pyTruthy(promo["active"]) && promo["factor"] != nil {
			baseValue := 0.0
			if base != nil {
				baseValue = *base
			}
			if factor, ok := asFloat(promo["factor"]); ok {
				scaled := baseValue * factor
				effective = &scaled
			}
		}
		access := "credits"
		if subscription[modelID] {
			access = "subscription"
		} else if promo != nil && pyTruthy(promo["active"]) {
			access = "trial"
		} else if base != nil && *base == 0.0 {
			access = "free"
		}
		isFree := effective != nil && *effective == 0.0
		name, _ := model["name"].(string)
		if name == "" {
			name = modelID
		}
		contextWindow := pyOr(model["maxInputTokens"], model["maxAllowedSize"])
		contextOptions := []any{}
		if window := mapOf(model["contextWindow"]); window != nil {
			if lengths := listOf(window["supportedLengths"]); lengths != nil {
				contextOptions = lengths
			}
		}
		reasoningEfforts := []any{}
		if reasoning != nil {
			if efforts := listOf(reasoning["supportedEfforts"]); efforts != nil {
				reasoningEfforts = efforts
			}
		}
		var defaultEffort any
		fixedEffort := any(nil)
		canDisable := any(nil)
		if reasoning != nil {
			defaultEffort = pyOr(reasoning["defaultEffort"], reasoning["effort"])
			fixedEffort = reasoning["effort"]
			canDisable = reasoning["canDisableThinking"]
		}
		description, _ := pyOr(model["descriptionZh"], model["descriptionEn"]).(string)
		variantOf := pairs[modelID]
		tierText := ""
		if subscription[modelID] {
			tierText = tierLabel
		}
		row := map[string]any{
			"id":                       modelID,
			"name":                     name,
			"context_window":           contextWindow,
			"context_options":          contextOptions,
			"max_output_tokens":        model["maxOutputTokens"],
			"supports_images":          pyTruthy(model["supportsImages"]) && !IsTextOnlyModel(modelID),
			"supports_tools":           pyTruthy(model["supportsToolCall"]),
			"only_reasoning":           pyTruthy(model["onlyReasoning"]),
			"reasoning_efforts":        reasoningEfforts,
			"default_reasoning_effort": defaultEffort,
			"can_disable_thinking":     canDisable,
			"fixed_effort":             fixedEffort,
			"temperature":              model["temperature"],
			"top_p":                    model["top_p"],
			"price_factor":             floatOrNil(base),
			"effective_price_factor":   floatOrNil(effective),
			"is_free":                  isFree,
			"access":                   access,
			"requires_plan":            subscription[modelID],
			"tier_label":               tierText,
			"promotion":                promo,
			"vendor":                   model["vendor"],
			"description":              description,
			"listed":                   variantOf == "",
			"variant_of":               variantOf,
		}
		rows = append(rows, row)
	}
	return rows
}

func floatOrNil(value *float64) any {
	if value == nil {
		return nil
	}
	return *value
}

// asFloat reads a JSON number the way float(x) does, accepting the shapes
// the config file can carry.
func asFloat(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		if err == nil {
			return parsed, true
		}
	}
	return 0, false
}

func readCatalogFile(path string) []map[string]any {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var payload any
	if json.Unmarshal(raw, &payload) != nil {
		return nil
	}
	root := mapOf(payload)
	if root == nil {
		return nil
	}
	models, ok := root["models"].([]any)
	if !ok {
		return nil
	}
	rows := []map[string]any{}
	for _, item := range models {
		if row := mapOf(item); row != nil {
			rows = append(rows, row)
		}
	}
	return rows
}

// CachedCatalog is the last fetched catalogue while it is inside the TTL.
// ttl < 0 means the shipped six-hour default; ttl 0 expires on any age > 0.
func CachedCatalog(realm string, ttl float64, now time.Time) []map[string]any {
	if ttl < 0 {
		ttl = CatalogTTLSeconds
	}
	path := CatalogCacheFile(realm)
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	age := now.Sub(info.ModTime()).Seconds()
	if age > ttl {
		return nil
	}
	return readCatalogFile(path)
}

// ShippedCatalog reads the packaged snapshot; empty when the local asset is
// absent or broken.
func ShippedCatalog() []map[string]any {
	if rows := readCatalogFile(CatalogAssetPath()); rows != nil {
		return rows
	}
	return []map[string]any{}
}

// CatalogCacheInfo reports where the current catalogue came from, for the
// console label.
func CatalogCacheInfo(realm string) map[string]any {
	path := CatalogCacheFile(realm)
	info, err := os.Stat(path)
	if err != nil {
		return map[string]any{"source": "shipped", "label": "随包快照", "at": 0}
	}
	return map[string]any{
		"source": "live", "label": CatalogConfigPath + "（上游）", "at": info.ModTime().Unix(),
	}
}

// CatalogEntries ports entries(): fresh cache, else the shipped snapshot,
// else nothing. Aliases are removed from either source and supports_images
// is re-derived for text-only models on the way out (older caches carry the
// upstream's wrong True).
func CatalogEntries(realm string) []map[string]any {
	rows := CachedCatalog(realm, CatalogTTLSeconds, time.Now())
	if rows == nil {
		rows = ShippedCatalog()
	}
	kept := []map[string]any{}
	for _, row := range rows {
		id, _ := row["id"].(string)
		if NonModelIDs[id] {
			continue
		}
		if pyTruthy(row["supports_images"]) && IsTextOnlyModel(id) {
			copied := map[string]any{}
			for key, value := range row {
				copied[key] = value
			}
			copied["supports_images"] = false
			row = copied
		}
		kept = append(kept, row)
	}
	return kept
}

// SaveCatalog writes the fetched catalogue beside the account store.
func SaveCatalog(realm string, models []map[string]any) (string, error) {
	path := CatalogCacheFile(realm)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return path, err
	}
	payload := map[string]any{
		"source":     CatalogConfigPath + " (live)",
		"fetched_at": time.Now().Format(time.RFC3339),
		"models":     models,
	}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(payload); err != nil {
		return path, err
	}
	raw := bytes.TrimRight(buffer.Bytes(), "\n")
	return path, os.WriteFile(path, raw, 0o644)
}

// RefreshCatalog fetches /v3/config and caches the parsed catalogue. Returns
// the number of models written (0 on any failure), so the caller can log a
// real outcome. doer nil uses a client with timeout; timeout <= 0 is 20s.
func RefreshCatalog(domain, token, uid, realm string, doer HTTPDoer, timeout time.Duration) int {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	if doer == nil {
		doer = &http.Client{Timeout: timeout}
	}
	url := "https://" + domain + CatalogConfigPath
	request, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return 0
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("X-User-Id", uid)
	request.Header.Set("X-Domain", domain)
	request.Header.Set("X-Product", "SaaS")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "WorkBuddy/5.9.4")
	response, err := doer.Do(request)
	if err != nil {
		return 0
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return 0
	}
	if response.StatusCode >= 400 {
		return 0
	}
	var payload any
	if json.Unmarshal(body, &payload) != nil {
		return 0
	}
	models := ParseConfig(payload, time.Now())
	if len(models) == 0 {
		return 0
	}
	if _, err := SaveCatalog(realm, models); err != nil {
		return 0
	}
	return len(models)
}

// CatalogEntry is the catalogue row for one model, bare name applied.
func CatalogEntry(model, realm string) map[string]any {
	name := BareModelName(model)
	for _, entry := range CatalogEntries(realm) {
		if id, _ := entry["id"].(string); id == name {
			return entry
		}
	}
	return nil
}

// ModelIsFree reports whether the model costs no credits on this realm. A
// model the catalogue does not describe is treated as paid: the conservative
// reading, because letting an unknown model through a floor meant to stop
// spending is the failure that costs money.
func ModelIsFree(model, realm string) bool {
	entry := CatalogEntry(model, realm)
	if entry == nil {
		return false
	}
	return pyTruthy(entry["is_free"])
}

// ModelListOptions are the operator knobs ListCatalogModels honours.
type ModelListOptions struct {
	Realm string
	// Models is the routing allow-list; "*" is a pattern, never a row.
	Models []string
	// ListedModels un-folds paid twins the operator wants in the picker.
	ListedModels []string
	// ExcludeModels is the blacklist (case-insensitive), e.g. routing
	// aliases the runtime answers with an invalid-model error.
	ExcludeModels []string
}

// ListCatalogModels ports list_models: every model the live catalogue
// advertises, minus the explicit blacklist, plus bare rows for declared ids
// the catalogue does not know.
func ListCatalogModels(opts ModelListOptions) []map[string]any {
	allowed := []string{}
	for _, name := range opts.Models {
		if name != "*" {
			allowed = append(allowed, name)
		}
	}
	extra := map[string]bool{}
	for _, name := range opts.ListedModels {
		extra[name] = true
	}
	blocked := map[string]bool{}
	for _, name := range opts.ExcludeModels {
		blocked[strings.ToLower(name)] = true
	}
	rows := []map[string]any{}
	seen := map[string]bool{}
	known := map[string]bool{}
	for _, entry := range CatalogEntries(opts.Realm) {
		modelID, _ := entry["id"].(string)
		if modelID != "" {
			known[modelID] = true
		}
		if modelID == "" || seen[modelID] {
			continue
		}
		if blocked[strings.ToLower(modelID)] {
			continue
		}
		listed := true
		if value, present := entry["listed"]; present {
			listed = pyTruthy(value)
		}
		if !listed && !extra[modelID] {
			continue
		}
		seen[modelID] = true
		rows = append(rows, CatalogModelRow(entry))
	}
	for _, modelID := range allowed {
		if seen[modelID] || known[modelID] {
			continue
		}
		if blocked[strings.ToLower(modelID)] {
			continue
		}
		seen[modelID] = true
		rows = append(rows, map[string]any{
			"id": modelID, "object": "model", "owned_by": "workbuddy",
			"display_name": modelID, "upstream_model": modelID,
		})
	}
	return rows
}
