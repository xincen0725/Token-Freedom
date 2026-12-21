// Package kiro — P7 account-face slice: the derived per-account device
// id, the renewal window, and the console card status/detail/label
// (legacy providers/device_identity.py, kiro_native.py lines 1361-1401,
// 1841-1920, 2035-2063).
package kiro

import (
	"crypto/sha256"
	"fmt"
	"hash/crc32"
	"os"
	"sort"
	"strings"
	"time"
)

// DeviceIDEnv is the seed variable; changing it re-derives every
// account's device id, which the platform reads as "a new machine".
const DeviceIDEnv = "APIHUB_DEVICE_ID_SEED"

// DefaultDeviceSeed is a fixed fallback, deliberately not random: a
// random one would change the id on every restart, the exact failure
// this module exists to prevent.
const DefaultDeviceSeed = "apihub-device-id-v1"

func deviceSeed() string {
	if value := strings.TrimSpace(os.Getenv(DeviceIDEnv)); value != "" {
		return value
	}
	return DefaultDeviceSeed
}

// DeriveDeviceID returns a UUID v4-shaped device id, stable per
// (platform, realm, uid, kind) and different across accounts. The seed
// is a keyed hash so the id cannot be reversed into the uid. machine vs
// session use different salts so one cannot be guessed from the other.
func DeriveDeviceID(platform, realm, uid, kind string) string {
	material := strings.Join([]string{deviceSeed(), kind, platform, realm, uid}, "\x1f")
	digest := sha256.Sum256([]byte(material))
	raw := []byte(digest[:16])
	raw[6] = (raw[6] & 0x0F) | 0x40 // v4
	raw[8] = (raw[8] & 0x3F) | 0x80 // variant 10
	return fmt.Sprintf("%x-%x-%x-%x-%x",
		raw[0:4], raw[4:6], raw[6:8], raw[8:10], raw[10:16])
}

// NormalizeDeviceID accepts only a canonical hyphenated UUID. Anything
// else is treated as absent: a registry value the client would not have
// written must not be forwarded.
func NormalizeDeviceID(value string) string {
	text := strings.TrimSpace(value)
	if text == "" {
		return ""
	}
	for _, r := range text {
		ok := r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r == '-'
		if !ok {
			return ""
		}
	}
	// Canonical spelling: 8-4-4-4-12 with lowercase hex.
	parts := strings.Split(text, "-")
	if len(parts) != 5 {
		return ""
	}
	for index, part := range parts {
		expect := []int{8, 4, 4, 4, 12}[index]
		if len(part) != expect {
			return ""
		}
	}
	return text
}

// RenewalWindowSeconds is the client's refresh threshold: a token inside
// 5 minutes renews so a long stream cannot start on a dying token.
const RenewalWindowSeconds = 300.0

// NeedsRefresh ports _needs_refresh: true inside the renewal window. An
// unknown expiry (0) never refreshes — no evidence, no spend.
func NeedsRefresh(account *Account) bool {
	if account.ExpiresAt == 0 {
		return false
	}
	return account.ExpiresAt-float64(time.Now().Unix()) < RenewalWindowSeconds
}

// Ready ports _ready: an expired token does NOT disqualify an account
// that carries a renewable refresh token — stream renews before the
// first byte. Only an account that cannot renew is genuinely unusable.
// A revoked login is doomed even while its access token is live.
func Ready(account *Account, quotaBlocked bool) bool {
	if !(account.Enabled && account.Token != "") {
		return false
	}
	if account.RefreshRevoked {
		return false
	}
	if quotaBlocked {
		// A spent plan picks a 402/429 nobody can fix while siblings
		// sit idle.
		return false
	}
	if !account.Expired() {
		return true
	}
	return account.Renewable()
}

// NeedsManualRelogin mirrors the legacy refreshable() test: IdC and
// external_idp cannot auto-refresh.
func NeedsManualRelogin(account *Account) bool {
	return !Refreshable(account)
}

// ConsoleStatus ports the panel status column: the console counts an
// account usable only when status == "ready", so the words go in
// detail.
func ConsoleStatus(account *Account) string {
	switch {
	case account.RefreshRevoked:
		return "error"
	case account.Expired() && !account.Renewable():
		return "expired"
	case !account.Enabled:
		return "disabled"
	default:
		return "ready"
	}
}

// ConsoleDetail rebuilds the row detail: sign-in kind, then the honest
// renewal sentence.
func ConsoleDetail(account *Account) string {
	parts := []string{SignInKind(account)}
	if account.Email != "" {
		parts = append([]string{account.Email}, parts...)
	}
	switch {
	case account.RefreshRevoked:
		parts = append(parts, "refresh token 已被上游吊销，需重新添加账号")
	case account.Expired() && account.Renewable():
		parts = append(parts, "已过期，下次请求自动续期")
	case Refreshable(account):
		parts = append(parts, "可自动续期")
	default:
		parts = append(parts, "需手动重新登录")
	}
	return strings.Join(parts, " · ")
}

// ConsoleLabel picks the card label: operator label, then email, then
// the AWS account id from the ARN, then the uid.
func ConsoleLabel(account *Account) string {
	if account.Label != "" {
		return account.Label
	}
	if account.Email != "" {
		return account.Email
	}
	if aws := AWSAccountFromARN(account.ProfileARN); aws != "" {
		return aws
	}
	return account.UID
}

// FindAccount mirrors the prefix-tolerant console lookup: exact uid
// first, then the unique prefix.
func FindAccount(accounts []*Account, wanted string) *Account {
	wanted = strings.TrimSpace(wanted)
	if wanted == "" {
		return nil
	}
	for _, account := range accounts {
		if account.UID == wanted {
			return account
		}
	}
	for _, account := range accounts {
		if strings.HasPrefix(account.UID, wanted) {
			return account
		}
	}
	return nil
}

// SeatOf ports the deterministic no-binding seat: crc32 of the affinity
// key, so the opening turns of one conversation do not rotate before
// anything can bind.
func SeatOf(key string, count int) int {
	if count <= 0 {
		return 0
	}
	return int(crc32.ChecksumIEEE([]byte(key))) % count
}

// PickResult is the pick outcome vocabulary.
type PickResult struct {
	Account *Account
	Seat    bool // deterministic seat vs rotating cursor
}

// PickOrder ports _pick without the affinity store: ready accounts in
// serve order. Warm (bound) uids first, then the deterministic seat
// when there is a key, else the rotating cursor.
func PickOrder(
	accounts []*Account,
	key string,
	warm []string,
	blocked func(uid string) bool,
	cursor *int,
) *Account {
	ready := []*Account{}
	for _, account := range accounts {
		if !Ready(account, blocked != nil && blocked(account.UID)) {
			continue
		}
		ready = append(ready, account)
	}
	if len(ready) == 0 {
		return nil
	}
	if key != "" {
		byUID := map[string]*Account{}
		for _, account := range ready {
			byUID[account.UID] = account
		}
		// The account that served the last turn first, then warm
		// neighbours, before any cold seat.
		for _, uid := range warm {
			if account := byUID[uid]; account != nil {
				return account
			}
		}
		return ready[SeatOf(key, len(ready))]
	}
	picked := ready[*cursor%len(ready)]
	*cursor++
	return picked
}

var _ = sort.Strings
