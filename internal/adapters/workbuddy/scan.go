// Package workbuddy — P8 desktop-scan slice: discover the credentials the
// WorkBuddy / CodeBuddy desktop client left on disk (legacy
// providers/workbuddy_scan.py lines 1-134).
//
// Location (measured on this machine, 18 files):
//
//	%LOCALAPPDATA%\CodeBuddyExtension\Data\Public\auth\workbuddy-desktop-ai.<ts>.<pid>.<uuid>.info
//
// Each file is JSON: {account, auth, accounts, allAccounts}. account.uid is
// plaintext; auth.accessToken and account.nickname are AES-GCM envelopes
// ({"$wbEncrypted": 1, …}) since the 2026-09-24 client.
//
// Decrypting needs a key that only exists inside the running client process,
// so this module deliberately stops at discovery: it reports what is on
// disk and says whether the token is readable. Importing an encrypted
// credential is the caller's problem (sign in through the browser instead,
// which always works).
//
// One account can appear many times — every sign-in writes a new file — so
// the newest file per uid wins.
package workbuddy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// AuthSubdir is the desktop client's credential directory under the
// platform's app-data root.
var AuthSubdir = []string{"CodeBuddyExtension", "Data", "Public", "auth"}

// FilePrefixes: both product lines share one account system, so both file
// prefixes count.
var FilePrefixes = []string{"workbuddy-desktop", "codebuddy-desktop"}

// AuthDir is the directory the desktop client writes credentials into.
func AuthDir() string {
	switch runtime.GOOS {
	case "windows":
		base := os.Getenv("LOCALAPPDATA")
		if base == "" {
			home, _ := os.UserHomeDir()
			base = filepath.Join(home, "AppData", "Local")
		}
		return filepath.Join(append([]string{base}, AuthSubdir...)...)
	case "darwin":
		home, _ := os.UserHomeDir()
		parts := append([]string{home, "Library", "Application Support"}, AuthSubdir...)
		return filepath.Join(parts...)
	default:
		home, _ := os.UserHomeDir()
		parts := append([]string{home, ".local", "share"}, AuthSubdir...)
		return filepath.Join(parts...)
	}
}

func isEnvelope(value any) bool {
	object, ok := value.(map[string]any)
	if !ok {
		return false
	}
	_, present := object["$wbEncrypted"]
	return present
}

// ScannedCredential is one discovered desktop credential.
type ScannedCredential struct {
	UID          string
	UIN          string
	File         string
	Path         string
	Mtime        float64
	Domain       string
	Encrypted    bool
	AccessToken  string
	RefreshToken string
	ExpiresAt    int64
	NeedsKey     bool
	Nickname     string
}

// AsRow renders the credential into the console map, using the legacy keys.
func (c ScannedCredential) AsRow() map[string]any {
	return map[string]any{
		"uid": c.UID, "uin": c.UIN, "file": c.File, "path": c.Path,
		"mtime": c.Mtime, "domain": c.Domain, "encrypted": c.Encrypted,
		"accessToken": c.AccessToken, "refreshToken": c.RefreshToken,
		"expiresAt": c.ExpiresAt, "needsKey": c.NeedsKey, "nickname": c.Nickname,
	}
}

// ScanResult is the scan's answer.
type ScanResult struct {
	OK       bool
	Dir      string
	Found    int
	Readable int
	Accounts []ScannedCredential
	Message  string
}

// readOneScanFile parses one .info file; nil for anything unreadable or
// without a uid.
func readOneScanFile(path string) *ScannedCredential {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var data map[string]any
	if json.Unmarshal(raw, &data) != nil {
		return nil
	}
	account, _ := data["account"].(map[string]any)
	auth, _ := data["auth"].(map[string]any)
	uid := strings.TrimSpace(strOr(account["uid"], ""))
	if uid == "" {
		return nil
	}
	token := auth["accessToken"]
	encrypted := isEnvelope(token)
	mtime := 0.0
	if info, err := os.Stat(path); err == nil {
		mtime = float64(info.ModTime().UnixNano()) / 1e9
	}
	access := ""
	if !encrypted {
		access = strOr(token, "")
	}
	refresh := ""
	if !isEnvelope(auth["refreshToken"]) {
		refresh = strOr(auth["refreshToken"], "")
	}
	nickname := ""
	if !isEnvelope(account["nickname"]) {
		nickname = strOr(account["nickname"], "")
	}
	expires := int64(0)
	if number, ok := jsonNumber(auth["expiresAt"]); ok {
		expires = int64(number)
	}
	return &ScannedCredential{
		UID: uid, UIN: strOr(account["uin"], ""),
		File: filepath.Base(path), Path: path, Mtime: mtime,
		Domain: strOr(auth["domain"], ""), Encrypted: encrypted,
		AccessToken: access, RefreshToken: refresh,
		ExpiresAt: expires, NeedsKey: encrypted, Nickname: nickname,
	}
}

// Scan lists the desktop credentials on disk, newest file per uid.
//
// Read-only: nothing is imported, and an encrypted token is reported as
// NeedsKey rather than silently skipped — the operator should know the
// account exists even when this gateway cannot read it.
//
// directory nil scans AuthDir(). A missing directory is not an error.
func Scan(directory string) ScanResult {
	root := directory
	if root == "" {
		root = AuthDir()
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		message := "未找到桌面客户端凭据目录"
		return ScanResult{OK: true, Dir: root, Message: message}
	}
	newest := map[string]*ScannedCredential{}
	names := []string{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".info") {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		matched := false
		for _, prefix := range FilePrefixes {
			if strings.HasPrefix(name, prefix) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		item := readOneScanFile(filepath.Join(root, name))
		if item == nil {
			continue
		}
		previous, ok := newest[item.UID]
		if !ok || item.Mtime > previous.Mtime {
			newest[item.UID] = item
		}
	}
	rows := make([]ScannedCredential, 0, len(newest))
	for _, item := range newest {
		rows = append(rows, *item)
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Mtime > rows[j].Mtime })
	readable := 0
	for _, row := range rows {
		if !row.NeedsKey {
			readable++
		}
	}
	message := "桌面客户端未登录过任何账号"
	if len(rows) > 0 {
		message = "发现 " + itoaW(len(rows)) + " 个桌面账号，其中 " +
			itoaW(readable) + " 个令牌可读"
	}
	return ScanResult{
		OK: true, Dir: root, Found: len(rows), Readable: readable,
		Accounts: rows, Message: message,
	}
}

// ImportScanned turns one scanned row into the import payload the account
// store accepts, refusing an encrypted or tokenless credential with the
// reason instead of a bare failure: the operator needs to know the account
// exists and why this gateway cannot read it.
//
// found is the scan to search (nil scans AuthDir()); realm is the target
// provider's realm; ok false carries the message.
func ImportScanned(found []ScannedCredential, uid, realm string) (map[string]any, bool, string) {
	var row *ScannedCredential
	for index := range found {
		if found[index].UID == uid {
			row = &found[index]
			break
		}
	}
	if row == nil {
		return nil, false, "扫描结果里没有 uid=" + uid
	}
	if row.NeedsKey {
		return nil, false, "该凭据已加密（客户端 5.11+），无法直接读取；请用浏览器登录导入"
	}
	if row.AccessToken == "" {
		return nil, false, "该凭据没有明文令牌"
	}
	domain := row.Domain
	if domain == "" {
		domain = "www.workbuddy.ai"
	}
	return map[string]any{
		"uid": row.UID, "nickname": row.Nickname, "domain": domain,
		"realm": realm, "accessToken": row.AccessToken,
		"refreshToken": row.RefreshToken, "expiresAt": row.ExpiresAt,
		"enabled": true,
	}, true, ""
}
