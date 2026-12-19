// Package trae ports the legacy providers/trae_native.py pure-function and
// data surface (P2 module #6b, the second native-adapter slice): catalogue
// row mapping, device identity, AES-GCM payload encryption, header/body
// synthesis, tool-call collection, image notes, usage extraction and SSE
// event mapping. Network, refresh loops and console wiring stay in the
// service layer.
package trae

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Protocol constants from the captured client (baseline docs).
var (
	Host       = "https://api5-normal-alisg.mchost.guru"
	TaskPath   = "/api/agent/v3/create_agent_task"
	AppID      = "6eefa01c-1036-4c7e-9ca5-d891f63bfcd8"
	AppVersion = "3.6.24"
	DeviceID   = "7712958310643680776"
	MachineID  = "810d9eb7e845b29d2655608596bee078c299602c45732c6876e187cad31310a1"
	LegacyUID  = "7712577259240506386"
)

// Secret is the fixed key material the upstream data-plane protocol uses
// (XOR-mix with the 8-byte request pin).
var Secret, _ = hex.DecodeString("6195f24ca4d430f8a4833de7db8dac37d148a084e7464a351ffa68585c16b955")

const MaxTools = 40

// ParseJSONObject decrypts a double-encoded JSON-string field into an object.
func ParseJSONObject(value any) map[string]any {
	if dict, ok := value.(map[string]any); ok {
		return dict
	}
	text, ok := value.(string)
	if !ok || strings.TrimSpace(text) == "" {
		return map[string]any{}
	}
	var decoded any
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		return map[string]any{}
	}
	if dict, ok := decoded.(map[string]any); ok {
		return dict
	}
	return map[string]any{}
}

// IsPaidVariant answers whether a model_detail_list entry describes the paid
// tier (name has "__max" style suffix).
func IsPaidVariant(modelName string) bool {
	name := modelName
	if !strings.Contains(name, "__") {
		return false
	}
	parts := strings.Split(name, "__")
	tail := strings.ToLower(strings.TrimSpace(parts[len(parts)-1]))
	return strings.HasSuffix(tail, "max")
}

// toIntSafe is the shared int coercion (nil/error -> 0).
func toIntSafe(v any) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case int:
		return t
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(t))
		return n
	default:
		return 0
	}
}

// CatalogRows turns a directory reply into catalogue rows (one per
// config_name with the best free-tier numbers and role list).
func CatalogRows(payload any) []map[string]any {
	dict, ok := payload.(map[string]any)
	if !ok {
		return nil
	}
	merged := map[string]map[string]any{}
	order := []string{}
	groups, _ := dict["function_configs"].([]any)
	for _, groupRaw := range groups {
		group, ok := groupRaw.(map[string]any)
		if !ok {
			continue
		}
		role := asString(group["function"])
		configs, _ := group["config_info_list"].([]any)
		for _, configRaw := range configs {
			config, ok := configRaw.(map[string]any)
			if !ok {
				continue
			}
			if config["config_switch"] == false {
				continue
			}
			if config["is_invisible_to_user"] == true {
				continue
			}
			key := asString(config["config_name"])
			if key == "" {
				continue
			}
			if strings.HasPrefix(key, "custom_") {
				continue
			}
			display, _ := config["display_config"].(map[string]any)
			capability := asString(display["model_capability"])
			if capability == "" {
				continue
			}
			details := []map[string]any{}
			for _, d := range config["model_detail_list"].([]any) {
				if row, ok := d.(map[string]any); ok {
					details = append(details, row)
				}
			}
			freeDetails := []map[string]any{}
			for _, detail := range details {
				if !IsPaidVariant(asString(detail["model_name"])) {
					freeDetails = append(freeDetails, detail)
				}
			}
			if len(freeDetails) > 0 {
				details = freeDetails
			}
			promptBudget := 0
			outputCeiling := 0
			turns := 0
			for _, detail := range details {
				if v := toIntSafe(detail["prompt_max_tokens"]); v > promptBudget {
					promptBudget = v
				}
				if v := toIntSafe(detail["max_tokens"]); v > outputCeiling {
					outputCeiling = v
				}
				if v := toIntSafe(detail["max_turn"]); v > turns {
					turns = v
				}
			}
			window, _ := config["context_window_tokens"].(map[string]any)
			windowMax := 0
			if window != nil {
				windowMax = toIntSafe(window["dev"])
				if windowMax == 0 {
					windowMax = toIntSafe(window["max"])
				}
			}
			if windowMax < promptBudget {
				windowMax = promptBudget
			}
			var extraVal any
			for _, detail := range details {
				if detail["model_extra_config"] != nil {
					extraVal = detail["model_extra_config"]
					break
				}
			}
			if extraVal == nil {
				extraVal = ""
			}
			extra := ParseJSONObject(extraVal)
			efforts, _ := config["reasoning_effort_config"].(map[string]any)
			row := map[string]any{
				"key":                      key,
				"display_name":             firstNonEmpty(asString(display["display_name"]), key),
				"free":                     nil,
				"requires_plan":            nil,
				"note":                     "",
				"context_window":           promptBudget,
				"context_window_max":       windowMax,
				"max_output_tokens":        outputCeiling,
				"supports_image":           display["multimodal"] == true,
				"supports_tools":           boolDefault(extraFunc(extra, "native_function_call"), true),
				"reasoning_efforts":        stringList(efforts["options"]),
				"default_reasoning_effort": efforts["default_level"],
				"is_default":               config["is_default"] == true,
				"model_type":               capability,
				"fee_level":                display["fee_model_level"],
				"max_turns":                nilValue(turns),
				"is_beta":                  display["is_beta"] == true,
				"is_new":                   display["is_new"] == true,
				"agents":                   []any{role},
			}
			if row["context_window"].(int) == 0 && window != nil {
				row["context_window"] = toIntSafe(window["dev"])
			}
			seen := merged[key]
			if seen == nil {
				merged[key] = row
				order = append(order, key)
				continue
			}
			if role != "" && !containsAny(seen["agents"], role) {
				seen["agents"] = append(seen["agents"].([]any), role)
			}
			for _, field := range []string{"context_window", "context_window_max", "max_output_tokens"} {
				if num, ok := asInt(seen[field]); ok {
					if offered, ok2 := asInt(row[field]); ok2 && offered > num {
						seen[field] = offered
					}
				}
			}
			if row["max_turns"] != nil {
				cur := 0
				if v, ok := asInt(seen["max_turns"]); ok {
					cur = v
				}
				if offered, ok := asInt(row["max_turns"]); ok && offered > cur {
					seen["max_turns"] = offered
				}
			}
			if len(stringList(row["reasoning_efforts"])) > 0 && len(stringList(seen["reasoning_efforts"])) == 0 {
				seen["reasoning_efforts"] = row["reasoning_efforts"]
				seen["default_reasoning_effort"] = row["default_reasoning_effort"]
			}
			seen["is_default"] = seen["is_default"] == true || row["is_default"] == true
			seen["supports_image"] = seen["supports_image"] == true || row["supports_image"] == true
			seen["supports_tools"] = seen["supports_tools"] == true || row["supports_tools"] == true
			seen["is_beta"] = seen["is_beta"] == true || row["is_beta"] == true
			seen["is_new"] = seen["is_new"] == true || row["is_new"] == true
		}
	}
	out := make([]map[string]any, 0, len(order))
	for _, key := range order {
		out = append(out, merged[key])
	}
	return out
}

func asString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int:
		return strconv.Itoa(t)
	case nil:
		return ""
	default:
		return fmt.Sprintf("%v", v)
	}
}

func asInt(v any) (int, bool) {
	switch t := v.(type) {
	case int:
		return t, true
	case float64:
		return int(t), true
	default:
		return 0, false
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func boolDefault(v any, fallback bool) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return fallback
}

func extraFunc(extra map[string]any, key string) any {
	if extra == nil {
		return true
	}
	if v, ok := extra[key]; ok {
		return v
	}
	return true
}

func stringList(v any) []string {
	switch t := v.(type) {
	case []any:
		out := []string{}
		for _, item := range t {
			out = append(out, asString(item))
		}
		return out
	case []string:
		return t
	default:
		return nil
	}
}

func containsAny(list any, want string) bool {
	items := stringList(list)
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func nilValue(n int) any {
	if n == 0 {
		return nil
	}
	return n
}

// DeviceIdentity derives the per-account (device_id, machine_id) in the
// official client's shapes.
func DeviceIdentity(uid string) (string, string) {
	if uid == LegacyUID {
		return DeviceID, MachineID
	}
	machine := sha256Hex("machine:" + uid)
	digest := sha256Hex("device:" + uid)
	digits := ""
	for _, ch := range digest {
		if ch >= '0' && ch <= '9' {
			digits += string(ch)
		}
	}
	if len(digits) < 19 {
		digits += strings.Repeat("0", 19-len(digits))
	}
	return digits[:19], machine
}

func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// DeriveKey mixes the fixed SECRET with the request pin.
func DeriveKey(pin []byte) ([]byte, error) {
	if len(pin) != 8 {
		return nil, fmt.Errorf("pin must be 8 bytes")
	}
	key := append([]byte{}, Secret[:8]...)
	for i := 0; i < 8; i++ {
		key[i] ^= pin[i]
	}
	return append(key, Secret[8:32]...), nil
}

func randBytes(n int) []byte {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return buf
}

// Returns (base64_body, pin_hex, requested_at).
func Encrypt(plaintext []byte, ts *int64, pin []byte) (string, string, string, error) {
	if pin == nil {
		pin = randBytes(8)
	}
	var timestamp int64
	if ts != nil {
		timestamp = *ts
	} else {
		timestamp = time.Now().Unix()
	}
	nonce := randBytes(12)
	key, err := DeriveKey(pin)
	if err != nil {
		return "", "", "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", "", "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", "", "", err
	}
	sealed := gcm.Seal(nonce, nonce, plaintext, []byte(strconv.FormatInt(timestamp, 10)))
	return base64.StdEncoding.EncodeToString(sealed), hex.EncodeToString(pin), strconv.FormatInt(timestamp, 10), nil
}

// BuildHeaders builds the task-request header set.
func BuildHeaders(token, pinHex, ts string, deviceID, machineID string) map[string]string {
	if deviceID == "" {
		deviceID = DeviceID
	}
	if machineID == "" {
		machineID = MachineID
	}
	traceID := hex.EncodeToString(randBytes(16))
	return map[string]string{
		"Authorization":          "Cloud-IDE-JWT " + token,
		"x-ide-token":            token,
		"x-request-pin":          pinHex,
		"x-requested-at":         ts,
		"x-app-id":               AppID,
		"x-app-version":          AppVersion,
		"x-app-version-code":     "20261110",
		"x-ide-version":          AppVersion,
		"x-ide-version-code":     "20261110",
		"x-ide-version-type":     "stable",
		"x-device-id":            deviceID,
		"x-device-type":          "windows",
		"x-device-brand":         "All Series",
		"x-device-cpu":           "Intel",
		"x-machine-id":           machineID,
		"x-user-region":          "SG",
		"x-harness":              "1",
		"x-agent-host-type":      "0",
		"x-bridge-transport":     "aha",
		"x-ahanet-timeout":       "86400",
		"store-country-code":     "sg",
		"store-country-code-src": "uid",
		"x-custom-trace-id":      traceID,
		"traceparent":            "00-" + traceID + "-19e6f1b67fd5257d-01",
		"x-request-id":           "req_" + hex.EncodeToString(randBytes(16)),
		"User-Agent":             "TraeClient/TTNet",
		"Content-Type":           "application/json",
		"Accept":                 "*/*",
		"referer":                "https://coresg-normal.trae.ai" + TaskPath,
	}
}

// FlattenMessages is implemented in flatten.go (role-marked prompt rendering
// with compression caps); kept here as the documented entry.
// Encrypt/Decrypt and the collector/event mapping live in their own files: this
// file holds constants, catalogue mapping, device identity and headers.
