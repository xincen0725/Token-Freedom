// Package zcode — P7 relogin slice: the consent-flow poll judgement and
// the manual-refresh outcome vocabulary (legacy
// providers/zcode_native.py lines 1351-1380, 1509-1533, 1743-1788).
package zcode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// WaitFlowDecision is one poll round's judgement.
type WaitFlowDecision struct {
	// Token is the minted JWT, or "" while the flow is still running.
	Token string
	// Terminal says stop polling: the flow answered or died.
	Terminal bool
	// Failed says the flow ended without a token.
	Failed bool
}

// JudgementOfFlowPoll ports _wait_flow's body judgement: a ready flow
// hands back the JWT; failed/expired ends the poll; anything else keeps
// waiting. A 4xx or unreadable body keeps polling too — the flow is
// still open.
func JudgementOfFlowPoll(payload map[string]any) WaitFlowDecision {
	data := map[string]any{}
	if payload != nil {
		if inner, ok := payload["data"].(map[string]any); ok {
			data = inner
		}
	}
	status := stringOfZ(data["status"])
	switch status {
	case "ready":
		token := stringOfZ(data["token"])
		if token == "" {
			return WaitFlowDecision{Terminal: true, Failed: true}
		}
		return WaitFlowDecision{Token: token, Terminal: true}
	case "failed", "expired":
		return WaitFlowDecision{Terminal: true, Failed: true}
	default:
		return WaitFlowDecision{}
	}
}

// ReloginOutcome is the manual-refresh answer shape.
type ReloginOutcome struct {
	OK                bool
	AccountID         string
	ExpiresAt         int64
	PreviousExpiresAt int64
	Error             string
}

// FailedReloginOutcome is the "silent relogin did not get a token"
// answer: reported, never raised — the account is still readable, it
// just needs the one-time login script re-run.
func FailedReloginOutcome(accountID string, before int64) ReloginOutcome {
	return ReloginOutcome{
		OK: false, AccountID: accountID,
		ExpiresAt:         before,
		PreviousExpiresAt: before,
		Error: "静默重登失败：没有可用的 cookie / 浏览器 profile，" +
			"需要重新运行登录脚本",
	}
}

// PersistToken writes a recovered JWT back onto the account file: scan
// the account directory for the record whose id matches, rewrite its
// token field, and report whether it landed.
func PersistToken(directory, uid, token string) bool {
	info, err := os.Stat(directory)
	if err != nil || !info.IsDir() {
		return false
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(directory, entry.Name())
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var data map[string]any
		if json.Unmarshal(raw, &data) != nil {
			continue
		}
		if stringOfZ(data["id"]) != uid {
			continue
		}
		data["token"] = token
		next, err := json.MarshalIndent(data, "", "  ")
		if err != nil {
			return false
		}
		if os.WriteFile(path, next, 0o644) != nil {
			return false
		}
		return true
	}
	return false
}
