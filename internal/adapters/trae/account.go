package trae

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Account is one Trae credential; identity is (uid) and device ids derive
// from it unless captured ones are present.
type Account struct {
	UID          string
	Token        string
	RefreshToken string
	ExpiresAt    int64
	Path         string
	Label        string
	Nickname     string
	Email        string
	Enabled      bool
	EgressID     string
	Proxy        string
	DeviceID     string
	MachineID    string
	Raw          map[string]any
}

// Expired reports whether the token is past expiry.
func (a *Account) Expired() bool {
	return a.ExpiresAt != 0 && a.ExpiresAt <= time.Now().Unix()
}

// DeviceIDs answers the effective device pair (captured wins over derived).
func (a *Account) DeviceIDs() (string, string) {
	if a.DeviceID != "" && a.MachineID != "" {
		return a.DeviceID, a.MachineID
	}
	return DeviceIdentity(a.UID)
}

// AccountFromFile reads one credential file.
func AccountFromFile(path string) *Account {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil
	}
	token := strings.TrimSpace(asString(data["token"]))
	if token == "" {
		return nil
	}
	account, _ := data["account"].(map[string]any)
	if account == nil {
		account = map[string]any{}
	}
	stmt := filepath.Base(path)
	stem := strings.TrimSuffix(stmt, filepath.Ext(stmt))
	uid := asString(data["uid"])
	if uid == "" {
		uid = stem
	}
	// egress reads both spellings.
	egressID := asString(data["egress_id"])
	if egressID == "" {
		egressID = asString(data["egressId"])
	}
	enabled := true
	if v, ok := data["enabled"].(bool); ok {
		enabled = v
	}
	return &Account{
		UID:          uid,
		Token:        token,
		RefreshToken: asString(data["refresh_token"]),
		ExpiresAt:    asNumInt64(data["expired_at"]),
		Path:         path,
		Label:        asString(data["label"]),
		Nickname:     firstNonEmpty(asString(account["username"]), asString(data["nickname"])),
		Email:        asString(account["email"]),
		Enabled:      enabled,
		EgressID:     egressID,
		Proxy:        asString(data["proxy"]),
		DeviceID:     asString(data["device_id"]),
		MachineID:    asString(data["machine_id"]),
		Raw:          data,
	}
}

func asNumInt64(v any) int64 {
	switch t := v.(type) {
	case float64:
		return int64(t)
	case int:
		return int64(t)
	case string:
		var n int64
		for _, r := range t {
			if r < '0' || r > '9' {
				return 0
			}
			n = n*10 + int64(r-'0')
		}
		return n
	default:
		return 0
	}
}

// LoadAccounts reads every *.json account next to accountFile (the path may
// name the directory or one file inside it); settings.json/active_realm.json
// are metadata, not accounts.
func LoadAccounts(accountFile string) []*Account {
	if accountFile == "" {
		return nil
	}
	info, err := os.Stat(accountFile)
	if err != nil {
		return nil
	}
	directory := accountFile
	if !info.IsDir() {
		directory = filepath.Dir(accountFile)
	}
	if info.IsDir() == false {
		if dirInfo, err := os.Stat(directory); err != nil || !dirInfo.IsDir() {
			return nil
		}
	}
	matches, _ := filepath.Glob(filepath.Join(directory, "*.json"))
	sort.Strings(matches)
	out := []*Account{}
	for _, path := range matches {
		base := filepath.Base(path)
		if base == "settings.json" || base == "active_realm.json" {
			continue
		}
		if account := AccountFromFile(path); account != nil {
			out = append(out, account)
		}
	}
	return out
}
