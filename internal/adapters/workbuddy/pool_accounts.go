// Package workbuddy — P8 pool account loader: reads the account store the
// way legacy load_accounts does, decrypting enc:v1: values with the key file
// beside the accounts directory (workbuddy_atrest key path).
package workbuddy

import (
	"path/filepath"
)

// AccountKeyPath is the at-rest key file: accounts_dir().parent / ".key".
func AccountKeyPath(accountsDir string) string {
	return filepath.Join(filepath.Dir(filepath.Clean(accountsDir)), ".key")
}

// PoolDecode builds the account-file decoder: plaintext passes through; an
// enc:v1: value is opened with the key file beside the directory. A missing
// or wrong key answers "" for that value (the account is then skipped rather
// than loaded with an empty credential), matching legacy's per-account skip.
func PoolDecode(accountsDir string) func(string) string {
	return func(value string) string {
		if !IsAtRestEncrypted(value) {
			return value
		}
		key, err := AtRestKey(AccountKeyPath(accountsDir))
		if err != nil {
			return ""
		}
		plain, err := AtRestDecrypt(key, value)
		if err != nil {
			return ""
		}
		return plain
	}
}

// LoadPoolAccounts reads every account file under dir (plus the optional
// legacy fallback dir, read-only) and applies the stored gateway state
// overlays: bans, renames, exit bindings, reserve overrides and model caps.
func LoadPoolAccounts(dir, legacy string) []AccountFields {
	return LoadAccountsWithState(dir, legacy, PoolDecode(dir))
}
