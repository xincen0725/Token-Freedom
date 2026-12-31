package service

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/core/accountadmin"
	"github.com/xincen0725/token-freedom/internal/core/egress"
)

// WorkbuddyAccountAdmin performs the legacy WorkBuddyClient account admin
// methods over one account store. Test callers pass a temp accountsDir and a
// temp dataRoot; production callers (Registry) pass workbuddy.AccountsDir()
// and its parent.parent data root.
type WorkbuddyAccountAdmin struct {
	AccountsDir      string
	LegacyAccountDir string
	DataRoot         string
	LoginTransport   workbuddy.LoginTransport

	mu       sync.Mutex
	accounts []workbuddy.AccountFields
	loaded   bool
}

var refreshAccountLocks sync.Map // uid -> *sync.Mutex

func (a *WorkbuddyAccountAdmin) lockFor(uid string) *sync.Mutex {
	unit, _ := refreshAccountLocks.LoadOrStore(uid, &sync.Mutex{})
	return unit.(*sync.Mutex)
}

func (a *WorkbuddyAccountAdmin) ensureLoaded() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.loaded {
		return
	}
	a.accounts = workbuddy.LoadPoolAccounts(a.AccountsDir, a.LegacyAccountDir)
	a.loaded = true
}

func (a *WorkbuddyAccountAdmin) find(accountID string) (*workbuddy.AccountFields, error) {
	a.ensureLoaded()
	a.mu.Lock()
	defer a.mu.Unlock()
	for index := range a.accounts {
		acc := &a.accounts[index]
		if acc.UID == accountID || acc.Nickname == accountID {
			copyAcc := *acc
			return &copyAcc, nil
		}
	}
	return nil, &NoCapacityError{Message: fmt.Sprintf("unknown workbuddy account %q", accountID)}
}

// NoCapacityError mirrors legacy NoCapacity(status 503) raised by _find.
type NoCapacityError struct{ Message string }

func (e *NoCapacityError) Error() string { return e.Message }

func (a *WorkbuddyAccountAdmin) updateInMemory(uid string, mutate func(*workbuddy.AccountFields)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for index := range a.accounts {
		if a.accounts[index].UID == uid {
			mutate(&a.accounts[index])
		}
	}
}

// SetEnabled is legacy set_account_enabled: refuses enabling an account whose
// refresh token was revoked (AccountRevoked -> 400), writes state.set_enabled
// (and clears auto_disabled when enabling).
func (a *WorkbuddyAccountAdmin) SetEnabled(accountID string, enabled bool) (map[string]any, error) {
	account, err := a.find(accountID)
	if err != nil {
		return nil, err
	}
	if enabled && account.RefreshRevoked {
		return nil, &RefusalError{
			Status: 502, Code: "account_revoked", Type: "upstream_error",
			Message: "该账号的登录态已被上游吊销，需要重新登录才能启用",
		}
	}
	account.Enabled = enabled
	if enabled {
		if strings.HasPrefix(account.DisabledReason, "banned:") || account.DisabledReason == workbuddyRevokedReason {
			account.DisabledReason = ""
		}
		workbuddy.ClearAutoDisabled(a.AccountsDir, account.UID)
	}
	if err := workbuddy.SetEnabled(a.AccountsDir, account.UID, enabled); err != nil {
		return nil, &RefusalError{
			Status: 502, Code: "account_state_error", Type: "server_error",
			Message: fmt.Sprintf("账号状态写入失败：%v", err),
		}
	}
	a.updateInMemory(account.UID, func(acc *workbuddy.AccountFields) {
		acc.Enabled = enabled
		acc.DisabledReason = account.DisabledReason
	})
	message := "已停用"
	if enabled {
		message = "已启用"
	}
	return map[string]any{"ok": true, "account_id": account.UID, "enabled": enabled, "message": message}, nil
}

const workbuddyRevokedReason = "登录已过期，请重新登录"

// SetLabel is legacy set_account_label: stores label in gateway state.json.
func (a *WorkbuddyAccountAdmin) SetLabel(accountID, label string) (map[string]any, error) {
	account, err := a.find(accountID)
	if err != nil {
		return nil, err
	}
	cleaned, err := workbuddy.SetLabel(a.AccountsDir, account.UID, label)
	if err != nil {
		return nil, &RefusalError{
			Status: 502, Code: "account_state_error", Type: "server_error",
			Message: fmt.Sprintf("账号备注写入失败：%v", err),
		}
	}
	a.updateInMemory(account.UID, func(acc *workbuddy.AccountFields) {
		if cleaned != "" {
			acc.Label = cleaned
		} else {
			acc.Label = ""
		}
	})
	return map[string]any{
		"ok": true, "account_id": account.UID, "label": cleaned,
		"message": labelSavedMessage(cleaned),
	}, nil
}

func labelSavedMessage(cleaned string) string {
	if cleaned != "" {
		return "名称已保存"
	}
	return "名称已清空"
}

// SetEgress is legacy set_account_egress: validates slot exists & enabled
// via egressPool (optional), direct/empty unbinds.
func (a *WorkbuddyAccountAdmin) SetEgress(accountID, egressID string, pool *egress.Pool) (map[string]any, error) {
	account, err := a.find(accountID)
	if err != nil {
		return nil, err
	}
	slot := strings.TrimSpace(egressID)
	if slot != "" && strings.EqualFold(slot, "direct") {
		slot = ""
	}
	if slot != "" {
		if pool == nil {
			return nil, &RefusalError{
				Status: 502, Code: "egress_slot_unknown", Type: "server_error",
				Message: fmt.Sprintf("出口槽 %q 不存在（config.toml 与运行时槽位里都没有）", slot),
			}
		}
		spec, ok := pool.Get(slot)
		if !ok {
			return nil, &RefusalError{
				Status: 502, Code: "egress_slot_unknown", Type: "server_error",
				Message: fmt.Sprintf("出口槽 %q 不存在（config.toml 与运行时槽位里都没有）", slot),
			}
		}
		if !spec.Enabled {
			return nil, &RefusalError{
				Status: 502, Code: "egress_slot_disabled", Type: "server_error",
				Message: fmt.Sprintf("出口槽 %q 已停用", slot),
			}
		}
	}
	cleaned, err := workbuddy.SetEgress(a.AccountsDir, account.UID, slot)
	if err != nil {
		return nil, err
	}
	a.updateInMemory(account.UID, func(acc *workbuddy.AccountFields) { acc.EgressID = cleaned })
	message := "已改为直连"
	if cleaned != "" {
		message = "已绑定出口槽 " + cleaned
	}
	return map[string]any{"ok": true, "account_id": account.UID, "egress_id": cleaned, "message": message}, nil
}

// SetReserve mirrors legacy console_account_reserve: string trim / empty ->
// nil (inherit), numeric / numeric string converted, <0 -> error; writes
// state.set_reserve_override; never touches credential files.
func (a *WorkbuddyAccountAdmin) SetReserve(accountID string, raw any) (map[string]any, error) {
	account, err := a.find(accountID)
	if err != nil {
		return nil, err
	}
	if text, ok := raw.(string); ok {
		text = strings.TrimSpace(text)
		if text == "" {
			raw = nil
		} else if parsed, parseErr := strconv.ParseFloat(text, 64); parseErr == nil {
			raw = parsed
		} else {
			return nil, &AccountReserveBadRequest{Message: "reserve_credits_override must be a number"}
		}
	}
	var override *float64
	if raw != nil {
		switch typed := raw.(type) {
		case float64:
			value := typed
			override = &value
		case float32:
			value := float64(typed)
			override = &value
		case int:
			value := float64(typed)
			override = &value
		default:
			return nil, &AccountReserveBadRequest{Message: "reserve_credits_override must be a number"}
		}
	}
	stored, err := workbuddy.SetReserveOverride(a.AccountsDir, account.UID, override)
	if err != nil {
		return nil, &AccountReserveBadRequest{Message: err.Error()}
	}
	a.updateInMemory(account.UID, func(acc *workbuddy.AccountFields) {
		acc.ReserveCreditsOverride = stored
		if stored != nil {
			acc.ReserveCredits = *stored
		}
	})
	var storedAny any
	message := "已改为继承平台保留值"
	if stored != nil {
		storedAny = *stored
		if *stored == 0 {
			message = "已设为不保留（允许用尽）"
		} else {
			message = fmt.Sprintf("已设为保留 %g", *stored)
		}
	}
	return map[string]any{
		"ok": true, "account_id": account.UID, "reserve_credits_override": storedAny,
		"inherits": stored == nil, "message": message,
	}, nil
}

// AccountReserveBadRequest is legacy 400 ValueError from set_reserve_override.
type AccountReserveBadRequest struct{ Message string }

func (e *AccountReserveBadRequest) Error() string { return e.Message }

// Trash mirrors legacy workbuddy trash_account (workbuddy_native.py:3033-3072)
// line for line: find -> own path = AccountsDir/<safe_stem(uid)>.json; candidate =
// own if exists else account.Path; if candidate is a regular file outside
// AccountsDir (legacy read-only migration dir or another store) -> state.mark_removed
// tombstone (file untouched); else checked_path + move to <root>/trash/<ts>/.
func (a *WorkbuddyAccountAdmin) Trash(accountID string) (map[string]any, error) {
	account, err := a.find(accountID)
	if err != nil {
		return nil, &accountadmin.AccountFileError{Message: err.Error()}
	}
	root := a.AccountsDir
	stem, stemErr := accountadmin.SafeStem(account.UID)
	ownPath := ""
	if stemErr == nil {
		ownPath = filepath.Join(root, stem+".json")
	}
	candidate := ""
	if ownPath != "" && isRegularFile(ownPath) {
		candidate = ownPath
	} else if account.Path != "" {
		candidate = account.Path
	}
	rootAbs, _ := filepath.Abs(root)
	candAbs, _ := filepath.Abs(candidate)
	if candidate != "" && isRegularFile(candAbs) && !insideRoot(rootAbs, candAbs) {
		_ = workbuddy.MarkRemoved(root, account.UID)
		a.removeFromMemory(account.UID)
		return map[string]any{
			"ok": true, "account_id": account.UID, "removed": "gateway",
			"message": fmt.Sprintf("已从网关移除（只读迁移目录中的文件保持原样：%s）；要彻底删除请手动把该文件移出该目录", candidate),
		}, nil
	}
	checked, checkErr := accountadmin.CheckedPath(candidate, root, account.UID)
	if checkErr != nil {
		return nil, checkErr
	}
	dataRoot := a.DataRoot
	if dataRoot == "" {
		dataRoot = filepath.Dir(rootAbs)
	}
	destination, trashErr := accountadmin.Trash(checked, dataRoot, account.UID)
	if trashErr != nil {
		return nil, trashErr
	}
	_ = workbuddy.ClearAccountState(root, account.UID)
	a.removeFromMemory(account.UID)
	return map[string]any{
		"ok": true, "account_id": account.UID, "trashed": destination,
		"trash_path": destination, "message": "已移入回收站：" + destination,
	}, nil
}

func (a *WorkbuddyAccountAdmin) removeFromMemory(uid string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	kept := make([]workbuddy.AccountFields, 0, len(a.accounts))
	for _, row := range a.accounts {
		if row.UID != uid {
			kept = append(kept, row)
		}
	}
	a.accounts = kept
	a.loaded = true
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func insideRoot(rootAbs, targetAbs string) bool {
	rel, err := filepath.Rel(rootAbs, targetAbs)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// ReloadAccounts mirrors legacy reload_accounts: reload pool from disk, count
// ready accounts, return {"ok":True,"count":count,"message":"已载入 N 个可用账号"}.
func (a *WorkbuddyAccountAdmin) ReloadAccounts() map[string]any {
	a.mu.Lock()
	a.accounts = workbuddy.LoadPoolAccounts(a.AccountsDir, a.LegacyAccountDir)
	a.loaded = true
	accounts := make([]workbuddy.AccountFields, len(a.accounts))
	copy(accounts, a.accounts)
	a.mu.Unlock()
	count := 0
	now := float64(time.Now().Unix())
	for _, acc := range accounts {
		ready := acc.Enabled && !acc.RefreshRevoked && acc.AccessToken != "" && acc.Domain != "" &&
			acc.DisabledReason == "" && (acc.ExpiresAt == 0 || acc.ExpiresAt > now) &&
			(acc.CooldownUntil == 0 || acc.CooldownUntil <= now) &&
			!(acc.QuotaKnown && acc.QuotaRemaining <= 0)
		if ready {
			count++
		}
	}
	return map[string]any{"ok": true, "count": count, "message": fmt.Sprintf("已载入 %d 个可用账号", count)}
}

// Refresh mirrors legacy refresh_account: _find (AccountFileError when unknown),
// missing refresh token -> 200 with ok:false; clear revoked, lock per uid,
// exchange token, save own account file when in own directory, return summary.
func (a *WorkbuddyAccountAdmin) Refresh(accountID string) (map[string]any, error) {
	account, err := a.find(accountID)
	if err != nil {
		return nil, &accountadmin.AccountFileError{Message: err.Error()}
	}
	if strings.TrimSpace(account.RefreshToken) == "" {
		return map[string]any{
			"ok": false, "account_id": account.UID,
			"error":      "该账号没有 refresh token，需要重新登录",
			"expires_at": account.ExpiresAt,
		}, nil
	}
	account.RefreshRevoked = false
	account.RefreshRevokedAt = 0
	lock := a.lockFor(account.UID)
	lock.Lock()
	defer lock.Unlock()
	transport := a.LoginTransport
	if transport == nil {
		transport = workbuddy.HTTPLoginTransport(workbuddy.DefaultLoginTimeout)
	}
	before := account.ExpiresAt
	outcome := workbuddy.RefreshToken(account.Realm, account.UID, account.Domain, account.RefreshToken, account.EnterpriseID, transport)
	ok := false
	if !outcome.OK {
		if outcome.Terminal {
			account.RefreshRevoked = true
			account.RefreshRevokedAt = float64(time.Now().Unix())
			account.DisabledReason = workbuddyRevokedReason
			account.Enabled = false
			_ = workbuddy.SetAutoDisabled(a.AccountsDir, account.UID, workbuddyRevokedReason)
		}
	} else {
		account.AccessToken = outcome.AccessToken
		if outcome.RefreshTo != "" {
			account.RefreshToken = outcome.RefreshTo
		}
		account.ExpiresAt = float64(outcome.ExpiresAt)
		account.DisabledReason = ""
		account.RefreshRevoked = false
		account.RefreshRevokedAt = 0
		wasAuto := workbuddy.ClearAutoDisabled(a.AccountsDir, account.UID)
		if wasAuto {
			account.Enabled = true
			_ = workbuddy.SetEnabled(a.AccountsDir, account.UID, true)
		}
		// Write refreshed credentials to own directory (same _save payload).
		if saveErr := a.saveOwnAccount(account); saveErr != nil {
			return nil, saveErr
		}
		ok = true
	}
	a.updateInMemory(account.UID, func(acc *workbuddy.AccountFields) { *acc = *account })
	errMsg := ""
	if !ok {
		errMsg = account.DisabledReason
		if errMsg == "" {
			errMsg = "续期失败，凭据可能已失效，需要重新登录"
		}
	}
	return map[string]any{
		"ok": ok, "account_id": account.UID, "expires_at": account.ExpiresAt,
		"previous_expires_at": before, "error": errMsg,
	}, nil
}

// saveOwnAccount mirrors legacy WorkBuddyClient._save (AES-GCM at-rest,
// unmark_removed). Writes ONLY inside a.AccountsDir (never LegacyAccountDir).
func (a *WorkbuddyAccountAdmin) saveOwnAccount(account *workbuddy.AccountFields) error {
	if err := os.MkdirAll(a.AccountsDir, 0o755); err != nil {
		return err
	}
	stem, err := accountadmin.SafeStem(account.UID)
	if err != nil {
		return err
	}
	key, err := workbuddy.AtRestKey(workbuddy.AccountKeyPath(a.AccountsDir))
	if err != nil {
		return err
	}
	accessEnc, err := workbuddy.AtRestEncrypt(key, account.AccessToken)
	if err != nil {
		return err
	}
	refreshEnc, err := workbuddy.AtRestEncrypt(key, account.RefreshToken)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"uid": account.UID, "nickname": account.Nickname, "email": account.Email,
		"domain": account.Domain, "realm": account.Realm,
		"accessToken": accessEnc, "refreshToken": refreshEnc,
		"expiresAt": int(account.ExpiresAt), "enterpriseId": account.EnterpriseID,
		"enabled": account.Enabled, "source": "oauth",
		"refreshRevoked": account.RefreshRevoked, "refreshRevokedAt": account.RefreshRevokedAt,
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(a.AccountsDir, stem+".json")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		return err
	}
	account.Path = path
	_ = workbuddy.UnmarkRemoved(a.AccountsDir, account.UID)
	return nil
}

// WorkbuddyAccountAdmin returns (and caches per provider/accountsDir) the
// admin handler for one workbuddy provider, reading/writing only AccountsDir.
func (r *Registry) WorkbuddyAccountAdmin(providerID string) *WorkbuddyAccountAdmin {
	key := r.workbuddyAccountsDir(providerID) + "|" + providerID
	wbAdminMu.Lock()
	defer wbAdminMu.Unlock()
	if existing, ok := wbAdmins[key]; ok {
		return existing
	}
	admin := &WorkbuddyAccountAdmin{
		AccountsDir:      r.workbuddyAccountsDir(providerID),
		LegacyAccountDir: r.legacyWorkbuddyAccountFile(providerID),
	}
	wbAdmins[key] = admin
	return admin
}

var (
	wbAdminMu sync.Mutex
	wbAdmins  = map[string]*WorkbuddyAccountAdmin{}
)
