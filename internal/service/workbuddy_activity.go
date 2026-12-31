package service

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
)

var errStopProbe = errors.New("workbuddy probe done")

var (
	wbActivityRunnersMu sync.Mutex
	wbActivityRunners   = map[string]*workbuddy.ActivityRunner{}
	wbActivityStarted   = map[string]context.CancelFunc{}
)

// WorkbuddyActivityRunner returns the ActivityRunner for one workbuddy native
// provider (mirrors WorkBuddyClient's activity methods + runtime_settings).
func (r *Registry) WorkbuddyActivityRunner(providerID string) *workbuddy.ActivityRunner {
	wbActivityRunnersMu.Lock()
	defer wbActivityRunnersMu.Unlock()
	accountsDir := r.workbuddyAccountsDir(providerID)
	key := accountsDir + "|" + providerID
	if existing, ok := wbActivityRunners[key]; ok {
		return existing
	}
	dir := accountsDir
	runner := &workbuddy.ActivityRunner{
		Accounts: func() []workbuddy.ActivityAccountRun {
			pool := r.cachedWorkbuddyPool(providerID)
			var fields []workbuddy.AccountFields
			if pool != nil {
				pool.mu.Lock()
				fields = cloneAccounts(pool.accounts)
				pool.mu.Unlock()
			} else {
				fields = workbuddy.LoadPoolAccounts(dir, r.legacyWorkbuddyAccountFile(providerID))
			}
			out := make([]workbuddy.ActivityAccountRun, 0, len(fields))
			now := float64(time.Now().Unix())
			for _, account := range fields {
				ready := account.Enabled && !account.RefreshRevoked &&
					account.AccessToken != "" && account.Domain != "" &&
					account.DisabledReason == "" &&
					(account.ExpiresAt == 0 || account.ExpiresAt > now) &&
					(account.CooldownUntil == 0 || account.CooldownUntil <= now)
				if account.QuotaKnown && account.QuotaRemaining <= 0 {
					ready = false
				}
				out = append(out, workbuddy.ActivityAccountRun{
					UID: account.UID, Realm: account.Realm, Email: account.Email,
					Nickname: account.Nickname, AccessToken: account.AccessToken,
					Ready: ready, AccountsDir: dir,
				})
			}
			return out
		},
		RuntimeSettings: func() *runtimesettings.Settings { return r.Settings },
	}
	wbActivityRunners[key] = runner
	return runner
}

func (r *Registry) cachedWorkbuddyPool(providerID string) *workbuddyPool {
	if r == nil {
		return nil
	}
	workbuddyPoolsMu.Lock()
	defer workbuddyPoolsMu.Unlock()
	byID := workbuddyPools[r]
	if byID == nil {
		return nil
	}
	return byID[providerID]
}

func (r *Registry) workbuddyAccountsDir(providerID string) string {
	return workbuddy.AccountsDir()
}

// TestWorkbuddyAccount mirrors legacy WorkBuddyClient.test_account
// (workbuddy_native.py:4474-4545): find by uid or nickname; chosen model =
// model or first non-"*" provider model; MaxTokens 8 stream ping; consume
// TEXT_DELTA and REASONING_DELTA until 24 runes; return preview[:80].
func (r *Registry) TestWorkbuddyAccount(providerID, accountID, model string) map[string]any {
	providerIndex := -1
	for index := range r.Config {
		if r.Config[index].ID == providerID {
			providerIndex = index
			break
		}
	}
	if providerIndex < 0 {
		return map[string]any{"ok": false, "account_id": accountID, "message": "unknown provider"}
	}
	provider := r.Config[providerIndex]
	accountsDir := r.workbuddyAccountsDir(providerID)
	pool := r.cachedWorkbuddyPool(providerID)
	var accounts []workbuddy.AccountFields
	if pool != nil {
		pool.mu.Lock()
		accounts = cloneAccounts(pool.accounts)
		pool.mu.Unlock()
	} else {
		accounts = workbuddy.LoadPoolAccounts(accountsDir, provider.LegacyAccountFile)
	}
	var target *workbuddy.AccountFields
	for index := range accounts {
		if accounts[index].UID == accountID || accounts[index].Nickname == accountID {
			target = &accounts[index]
			break
		}
	}
	if target == nil {
		return map[string]any{
			"ok": false, "account_id": accountID,
			"message": "账号不在当前账号池里，可能已被移除或重新载入",
		}
	}
	// Legacy console_account_test fills model from settings.workbuddy_test_model
	// before calling client.test_account for platform workbuddy.
	chosen := model
	if chosen == "" && provider.Platform == "workbuddy" && r.Settings != nil {
		chosen = r.Settings.WorkbuddyTestModel
	}
	if chosen == "" {
		for _, item := range provider.Models {
			if item != "*" {
				chosen = item
				break
			}
		}
	}
	if chosen == "" {
		return map[string]any{
			"ok": false, "account_id": accountID, "message": "没有可用模型，无法测试",
		}
	}
	ping := "ping"
	request := contracts.CanonicalRequest{
		Model: chosen, MaxTokens: 8, Stream: true,
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: &ping}},
	}
	started := time.Now()
	preview := ""
	failedMessage := ""
	broke := false
	_, promptMode := "", "passthrough"
	if r.Settings != nil {
		_, promptMode = r.Settings.Prompt()
	}
	opts := workbuddy.StreamPublicOptions{
		Platform: provider.Platform, Realm: target.Realm,
		Model: chosen, Pinned: target, PromptMode: promptMode,
	}
	var transport workbuddy.ChatTransport
	if pool != nil {
		transport = pool.chatTransport
	} else if override, present := WorkbuddyChatTransport[providerID]; present {
		transport = override
	}
	err := workbuddy.StreamTurn(accounts, request, opts, func(event contracts.CanonicalEvent) error {
		if event.Type == contracts.EventTypeError {
			if event.Error != nil {
				failedMessage = event.Error.Message
			} else {
				failedMessage = "upstream error"
			}
			return errStopProbe
		}
		if (event.Type == contracts.EventTypeTextDelta || event.Type == contracts.EventTypeReasoningDelta) && event.Delta != nil {
			preview += *event.Delta
			if runeCount(preview) >= 24 {
				broke = true
				return errStopProbe
			}
		}
		return nil
	}, transport)
	latency := int(time.Since(started).Seconds() * 1000)
	if failedMessage != "" {
		return map[string]any{
			"ok": false, "account_id": accountID, "message": failedMessage, "latency_ms": latency,
		}
	}
	if err != nil && !broke {
		return map[string]any{
			"ok": false, "account_id": accountID, "message": err.Error(), "latency_ms": latency,
		}
	}
	if preview == "" {
		return map[string]any{
			"ok": false, "account_id": accountID,
			"message":    "上游返回成功但没有任何文本增量",
			"latency_ms": latency,
		}
	}
	runes := []rune(preview)
	if len(runes) > 80 {
		runes = runes[:80]
	}
	return map[string]any{
		"ok": true, "account_id": accountID, "model": chosen,
		"message": "出词正常", "preview": string(runes), "latency_ms": latency,
	}
}

func runeCount(text string) int { return len([]rune(text)) }

func (r *Registry) legacyWorkbuddyAccountFile(providerID string) string {
	for _, provider := range r.Config {
		if provider.ID == providerID {
			return provider.LegacyAccountFile
		}
	}
	return ""
}

// WorkbuddyChatTransportSetForTest overrides (or clears with nil) the HTTP
// transport used by workbuddy probes and turns for providerID, mirroring
// WorkbuddyChatTransport map access for external packages (httpd tests).
func (r *Registry) WorkbuddyChatTransportSetForTest(providerID string, transport workbuddy.ChatTransport) {
	if transport == nil {
		delete(WorkbuddyChatTransport, providerID)
	} else {
		WorkbuddyChatTransport[providerID] = transport
	}
}

// StartWorkbuddyActivity mirrors legacy WorkBuddyClient.start_activity:
// idempotent per providerID — starts ActivityLoop in a background goroutine
// with a cancel handle (legacy keeps _activity_task and refuses to start twice).
func (r *Registry) StartWorkbuddyActivity(ctx context.Context, providerID string) {
	wbActivityRunnersMu.Lock()
	if _, running := wbActivityStarted[providerID]; running {
		wbActivityRunnersMu.Unlock()
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	child, cancel := context.WithCancel(ctx)
	wbActivityStarted[providerID] = cancel
	wbActivityRunnersMu.Unlock()

	runner := r.WorkbuddyActivityRunner(providerID)
	go runner.ActivityLoop(child)
}

// StopWorkbuddyActivity stops a started workbuddy activity loop (tests/lifecycle).
func (r *Registry) StopWorkbuddyActivity(providerID string) {
	wbActivityRunnersMu.Lock()
	defer wbActivityRunnersMu.Unlock()
	if cancel, ok := wbActivityStarted[providerID]; ok {
		cancel()
		delete(wbActivityStarted, providerID)
	}
}
