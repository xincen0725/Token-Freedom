// Package qoder — P7 check-in slice: the machine identity chain, the
// desktop campaign headers, the 10:00 UTC+8 activity window, and the
// per-account claim pass (legacy providers/qoder_checkin.py lines
// 46-576).
package qoder

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Check-in wire constants from the legacy module.
const (
	openapiIntl       = "https://openapi.qoder.sh"
	campaignsPath     = "/sash/api/v1/me/campaigns"
	desktopClientType = "10"
	desktopVersion    = "0.4.8"
	desktopUA         = "Qoder"
	runtimeEnvIntl    = "3"
	identityFileName  = "machine_identity.json"
)

var utc8 = time.FixedZone("UTC+8", 8*3600)

// MachineIdentity is the desktop machine credential the campaigns
// endpoint expects.
type MachineIdentity struct {
	Token       string
	MachineType string
	MachineCode string
	Source      string
}

// Available reports whether a real identity token is present.
func (i MachineIdentity) Available() bool { return i.Token != "" }

// CheckinResult is one account's pass outcome.
type CheckinResult struct {
	OK       bool
	Message  string
	Claimed  []string
	Earned   int
	Already  []string
	Blocked  []string
	Identity string
	NextAt   string
}

// IdentityFromEnv reads an identity pinned by the operator, no client
// required.
func IdentityFromEnv() (MachineIdentity, bool) {
	token := strings.TrimSpace(os.Getenv("QD_UMID_TOKEN"))
	if token == "" {
		return MachineIdentity{}, false
	}
	return MachineIdentity{
		Token:       token,
		MachineType: strings.TrimSpace(os.Getenv("QD_UMID_TYPE")),
		MachineCode: strings.TrimSpace(os.Getenv("QD_UMID_CODE")),
		Source:      "env",
	}, true
}

// LoadIdentityFile reads a previously captured identity; malformed
// content is "absent".
func LoadIdentityFile(path string) (MachineIdentity, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return MachineIdentity{}, false
	}
	var data map[string]any
	if json.Unmarshal(raw, &data) != nil {
		return MachineIdentity{}, false
	}
	token := strings.TrimSpace(firstNonEmptyQ(
		stringOfValueQ(data["machineToken"]), stringOfValueQ(data["machine_token"]),
	))
	if token == "" {
		return MachineIdentity{}, false
	}
	return MachineIdentity{
		Token:       token,
		MachineType: firstNonEmptyQ(stringOfValueQ(data["machineType"]), stringOfValueQ(data["machine_type"])),
		MachineCode: firstNonEmptyQ(stringOfValueQ(data["machineCode"]), stringOfValueQ(data["machine_code"])),
		Source:      "file",
	}, true
}

// SaveIdentityFile persists a captured identity. Never called with a
// fabricated value.
func SaveIdentityFile(path string, identity MachineIdentity) bool {
	if !identity.Available() {
		return false
	}
	payload := map[string]any{
		"machineToken": identity.Token,
		"machineType":  identity.MachineType,
		"machineCode":  identity.MachineCode,
		"captured_at":  time.Now().In(utc8).Format("2006-01-02T15:04:05"),
		"source":       identity.Source,
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return false
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o644); err != nil {
		return false
	}
	return os.Rename(tmp, path) == nil
}

// ComponentRunner runs the official runtime-info component.
type ComponentRunner func(exe, env, stdin string) (string, error)

// RunComponent is the production runner: the official machine-identity
// component, read-only capture.
func RunComponent(exe, env, stdin string) (string, error) {
	command := exec.Command(exe, env, "--account-stdin")
	command.Stdin = strings.NewReader(stdin)
	output, err := command.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return "", nil // the component answered, parse its stdout
		}
		return "", err
	}
	return string(output), nil
}

// ResolveMachineIdentity resolves the identity chain: env -> captured
// file -> component. Absence of all three is a normal degraded state.
//
// The component is only run when nothing is pinned or captured (or when
// force is set); a successful read is persisted so the next call never
// needs it again.
func ResolveMachineIdentity(uid, dataDir string, run ComponentRunner, force bool) MachineIdentity {
	if pinned, ok := IdentityFromEnv(); ok {
		return pinned
	}
	path := ""
	if dataDir != "" {
		path = filepath.Join(dataDir, identityFileName)
	}
	if path != "" && !force {
		if cached, ok := LoadIdentityFile(path); ok {
			return cached
		}
	}
	if run == nil {
		return MachineIdentity{Source: "absent"}
	}
	exe := findRuntimeInfo()
	if exe == "" {
		return MachineIdentity{Source: "absent"}
	}
	stdin := `{"account":"` + uid + `"}` + "\n"
	output, err := run(exe, runtimeEnvIntl, stdin)
	if err != nil || strings.TrimSpace(output) == "" {
		return MachineIdentity{Source: "error"}
	}
	var data map[string]any
	if json.Unmarshal([]byte(strings.TrimSpace(output)), &data) != nil {
		return MachineIdentity{Source: "bad-json"}
	}
	token := strings.TrimSpace(stringOfValueQ(data["machineToken"]))
	identity := MachineIdentity{
		Token:       token,
		MachineType: stringOfValueQ(data["machineType"]),
		MachineCode: stringOfValueQ(data["machineCode"]),
		Source:      "runtime-info",
	}
	if !identity.Available() {
		identity.Source = "empty"
		return identity
	}
	if path != "" {
		SaveIdentityFile(path, identity)
	}
	return identity
}

// findRuntimeInfo locates the official component: runtime-info(.exe)
// beside its sgsdk.dll (Windows) in the Qoder install dir or
// QD_UMID_DIR.
func findRuntimeInfo() string {
	exeName := "runtime-info"
	if os.PathSeparator == '\\' {
		exeName += ".exe"
	}
	if dir := strings.TrimSpace(os.Getenv("QD_UMID_DIR")); dir != "" {
		if candidate := filepath.Join(dir, exeName); fileExistsQ(candidate) {
			return candidate
		}
	}
	local := os.Getenv("LOCALAPPDATA")
	if local != "" {
		for _, name := range []string{"Qoder", "Qoder CN"} {
			candidate := filepath.Join(local, "Programs", name, "resources", "umid", exeName)
			if fileExistsQ(candidate) {
				if os.PathSeparator == '\\' && !fileExistsQ(filepath.Join(filepath.Dir(candidate), "sgsdk.dll")) {
					continue
				}
				return candidate
			}
		}
	}
	return ""
}

func fileExistsQ(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// DesktopHeaders is the header set the official desktop uses for the
// campaigns endpoint. Only a real machine identity is accompanied by
// the cosy-machine* set: the server treats a derived set as a
// non-official client and hides claimable activities (measured).
func DesktopHeaders(account CosyAccount, identity MachineIdentity) map[string]string {
	headers := map[string]string{
		"Accept":          "application/json",
		"User-Agent":      desktopUA,
		"Authorization":   "Bearer " + account.AccessToken,
		"cosy-clienttype": desktopClientType,
		"cosy-version":    desktopVersion,
	}
	if identity.Available() {
		headers["cosy-machineid"] = identity.MachineCode
		headers["cosy-machinetoken"] = identity.Token
		headers["cosy-machinetype"] = identity.MachineType
	}
	return headers
}

// NextWindow is the next 10:00 (UTC+8) boundary; the activity refreshes
// on that clock.
func NextWindow(now time.Time) time.Time {
	if now.IsZero() {
		now = time.Now().In(utc8)
	} else {
		now = now.In(utc8)
	}
	boundary := time.Date(now.Year(), now.Month(), now.Day(), 10, 0, 0, 0, utc8)
	if !now.Before(boundary) {
		boundary = boundary.Add(24 * time.Hour)
	}
	return boundary
}

// SecondsUntilBoundary is the sleep length to the next 10:00, never
// zero: zero would make the loop spin on the boundary second.
func SecondsUntilBoundary(now time.Time) float64 {
	if now.IsZero() {
		now = time.Now().In(utc8)
	} else {
		now = now.In(utc8)
	}
	seconds := NextWindow(now).Sub(now).Seconds()
	if seconds < 60.0 {
		return 60.0
	}
	return seconds
}

// fieldQ reads a field the API spells in camelCase (and sometimes
// snake_case).
func fieldQ(row map[string]any, names ...string) any {
	for _, name := range names {
		if value, ok := row[name]; ok && value != nil {
			return value
		}
	}
	return nil
}

// campaignRows pulls the campaign list out of the payload.
func campaignRows(payload map[string]any) []map[string]any {
	raw, ok := payload["campaigns"].([]any)
	if !ok {
		return []map[string]any{}
	}
	out := []map[string]any{}
	for _, row := range raw {
		if campaign, ok := row.(map[string]any); ok {
			out = append(out, campaign)
		}
	}
	return out
}

// campaignName reads the zh/en placement title first, then falls back
// to the campaign key/id.
func campaignName(campaign map[string]any) string {
	if placements, ok := campaign["placements"].([]any); ok {
		for _, rawPlacement := range placements {
			placement, ok := rawPlacement.(map[string]any)
			if !ok {
				continue
			}
			content, ok := placement["content"].(map[string]any)
			if !ok {
				continue
			}
			zh, _ := content["zh"].(map[string]any)
			en, _ := content["en"].(map[string]any)
			for _, title := range []any{zh["title"], en["title"]} {
				if text, ok := title.(string); ok && strings.TrimSpace(text) != "" {
					return strings.TrimSpace(text)
				}
			}
		}
	}
	for _, value := range []any{
		fieldQ(campaign, "campaignKey", "campaign_key"),
		fieldQ(campaign, "campaignId", "campaign_id"),
	} {
		if text := stringOfValueQ(value); text != "" {
			return text
		}
	}
	return "-"
}

// CampaignsFetcher is the HTTP seam for the two campaign calls.
type CampaignsFetcher interface {
	FetchCampaigns(headers map[string]string) (map[string]any, string)
	ClaimCampaign(campaignID string, headers map[string]string) (bool, string)
}

// RunCheckin is one account, one check-in pass. No early refusal when
// the identity is missing: ask, then report what the server actually
// returned — a forged or absent identity sees only already-claimed
// campaigns, which is why the outcome reads from the rows, not from
// showCampaign.
func RunCheckin(account CosyAccount, dataDir string, fetcher CampaignsFetcher, run ComponentRunner, forceReCapture bool) CheckinResult {
	identity := ResolveMachineIdentity(account.UID, dataDir, run, false)
	nextAt := NextWindow(time.Time{}).Format("01-02 15:04")
	payload, fetchErr := fetcher.FetchCampaigns(DesktopHeaders(account, identity))
	if fetchErr != "" {
		return CheckinResult{OK: false, Message: "活动列表获取失败：" + fetchErr, Identity: identity.Source, NextAt: nextAt}
	}
	if !showCampaignQ(payload) {
		// A cached identity the server no longer accepts is re-captured
		// once; an identity pinned through the environment is the
		// operator's call and stays.
		refreshed := ResolveMachineIdentity(account.UID, dataDir, run, true)
		if refreshed.Available() && refreshed.Token != identity.Token {
			identity = refreshed
			payload, fetchErr = fetcher.FetchCampaigns(DesktopHeaders(account, identity))
			if fetchErr != "" {
				return CheckinResult{OK: false, Message: "活动列表获取失败：" + fetchErr, Identity: identity.Source, NextAt: nextAt}
			}
		}
		if !showCampaignQ(payload) {
			hint := "本机没有可用机器身份：安装 Qoder 客户端后执行 capture，或设置 QD_UMID_TOKEN"
			if identity.Available() {
				hint = "请重新采集一次（force），或确认 QD_UMID_TOKEN 未过期"
			}
			return CheckinResult{
				OK:       false,
				Message:  "服务端隐藏了活动列表（机器身份未被认可）：" + hint,
				Identity: identity.Source,
				NextAt:   nextAt,
			}
		}
		_ = forceReCapture
	}
	result := CheckinResult{Identity: identity.Source, NextAt: nextAt}
	for _, campaign := range campaignRows(payload) {
		name := campaignName(campaign)
		status := strings.ToUpper(stringOfValueQ(fieldQ(campaign, "claimStatus", "claim_status")))
		action := strings.ToUpper(stringOfValueQ(fieldQ(campaign, "actionType", "action_type")))
		if status == "CLAIMED" {
			result.Already = append(result.Already, name)
			continue
		}
		if status != "CLAIMABLE" {
			continue
		}
		if action != "" && action != "CLAIM_BENEFIT" {
			continue
		}
		campaignID := stringOfValueQ(fieldQ(campaign, "campaignId", "campaign_id"))
		if campaignID == "" {
			continue
		}
		ok, detail := fetcher.ClaimCampaign(campaignID, DesktopHeaders(account, identity))
		if ok {
			benefit, _ := campaign["benefit"].(map[string]any)
			amount := 0
			if number, ok := numberOfQ(benefit["amount"]); ok {
				amount = int(number)
			}
			result.Claimed = append(result.Claimed, name)
			result.Earned += amount
		} else if detail != "" {
			result.Blocked = append(result.Blocked, name+":"+detail)
		}
	}
	// Measured: the claimable daily campaign is only returned for a
	// recognised device. An empty list means "hidden", not "already
	// claimed".
	switch {
	case len(result.Claimed) > 0:
		result.Message = "领取成功 +" + itoaIntQ(result.Earned) + " Credits（" + strings.Join(result.Claimed, "、") + "）"
	case len(result.Already) > 0 && identity.Available():
		result.Message = "今日已领取（" + strings.Join(result.Already, "、") + "）"
	case len(result.Already) > 0:
		result.Message = "今日已领取（" + strings.Join(result.Already, "、") + "）；注意：本机没有机器身份，服务端隐藏了可领取的每日活动"
	case len(result.Blocked) > 0:
		joined := strings.Join(result.Blocked, "; ")
		if len(joined) > 200 {
			joined = joined[:200]
		}
		result.Message = "领取未成功：" + joined
	case !identity.Available():
		result.Message = "机器身份缺失：服务端隐藏了每日活动。安装 Qoder 客户端后采集一次"
		result.Blocked = append(result.Blocked, "no_machine_identity")
	default:
		result.Message = "当前没有可领取的活动"
	}
	result.OK = len(result.Blocked) == 0
	return result
}

func showCampaignQ(payload map[string]any) bool {
	flag, ok := payload["showCampaign"].(bool)
	if !ok {
		return true
	}
	return flag
}

func stringOfValueQ(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

func numberOfQ(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	}
	return 0, false
}

func firstNonEmptyQ(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func itoaIntQ(value int) string {
	if value == 0 {
		return "0"
	}
	if value < 0 {
		return "-" + itoaIntQ(-value)
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}
