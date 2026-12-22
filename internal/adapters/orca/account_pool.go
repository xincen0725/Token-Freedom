// Package orca — P8 account-pool slice: the file-backed account collection
// (legacy vendor/orca2api/accounts.py lines 430-626). AccountPool answers
// "which accounts exist, what are their credentials, who can still work";
// the rate pool (RatePool) answers "how many requests each one may send".
// The panel renames and deletes touch only this file; the rate pool rebuilds
// by fingerprint, and a changed account is a changed window.
package orca

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// AccountPool is the accounts/ directory's collection.
type AccountPool struct {
	mu       sync.Mutex
	dir      string
	accounts []*Account
	// seenstamp remembers each credential file's (mtime, size) at the last
	// reload. maybe_reload uses it to notice the desktop client renewed an
	// account behind the gateway's back.
	seenstamp map[string]stamp
	// Decode opens a credential file's text (at-rest decryption). nil means
	// plaintext JSON.
	Decode func(text string) (map[string]any, error)
}

type stamp struct {
	mtime int64
	size  int64
}

// NewAccountPool reads the directory once; a missing directory is simply
// zero accounts, not an error (the read must not create an empty accounts/
// shell in a data root being inspected).
func NewAccountPool(dir string) *AccountPool {
	pool := &AccountPool{dir: dir, seenstamp: map[string]stamp{}}
	pool.Reload()
	return pool
}

// Dir is the accounts/ directory this pool reads.
func (p *AccountPool) Dir() string { return p.dir }

// APIKeys reads api_keys.txt from the data root (the accounts directory's
// parent), one key per non-comment line.
func (p *AccountPool) APIKeys() []string {
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(p.dir), "api_keys.txt"))
	if err != nil {
		return []string{}
	}
	out := []string{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			out = append(out, line)
		}
	}
	return out
}

// Reload re-reads every *.json account file. settings.json is skipped (it
// is the data root's own config, not an account). A file that fails to
// parse is skipped with the rest still loaded.
func (p *AccountPool) Reload() {
	loaded := []*Account{}
	entries, err := os.ReadDir(p.dir)
	if err == nil {
		names := []string{}
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") && entry.Name() != "settings.json" {
				names = append(names, entry.Name())
			}
		}
		sort.Strings(names)
		for _, name := range names {
			path := filepath.Join(p.dir, name)
			account := p.accountFromFile(path, name)
			if account != nil {
				loaded = append(loaded, account)
			}
		}
	}
	p.mu.Lock()
	p.accounts = loaded
	p.mu.Unlock()
}

func (p *AccountPool) accountFromFile(path, filename string) *Account {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	text := string(raw)
	var data map[string]any
	if p.Decode != nil && strings.HasPrefix(strings.TrimSpace(text), "v1$") {
		decoded, err := p.Decode(text)
		if err != nil {
			return nil
		}
		data = decoded
	} else if json.Unmarshal(raw, &data) != nil {
		return nil
	}
	name, _ := data["name"].(string)
	if name == "" {
		name = strings.TrimSuffix(filename, ".json")
	}
	cookies := map[string]string{}
	if rawCookies, ok := data["cookies"].(map[string]any); ok {
		for key, value := range rawCookies {
			cookies[key] = stringifyAny(value)
		}
	}
	account := NewAccount(name, cookies)
	if proxy, ok := data["proxy"].(string); ok {
		account.Proxy = proxy
	}
	account.Path = path
	account.Apply(data)
	account.SaveFn = p.saveAccount
	return account
}

// saveAccount writes the account atomically: temp file then rename, half a
// file being worse than no file.
func (p *AccountPool) saveAccount(account *Account) error {
	if account.Path == "" {
		return nil
	}
	payload, err := json.MarshalIndent(account.ToDict(), "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(account.Path), 0o755); err != nil {
		return err
	}
	tmp := account.Path + ".tmp"
	if err := os.WriteFile(tmp, payload, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, account.Path)
}

// stamps snapshots (mtime, size) for every account file.
func (p *AccountPool) stamps() map[string]stamp {
	out := map[string]stamp{}
	entries, err := os.ReadDir(p.dir)
	if err != nil {
		return out
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") || entry.Name() == "settings.json" {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		out[entry.Name()] = stamp{mtime: info.ModTime().UnixNano(), size: info.Size()}
	}
	return out
}

// MaybeReload reloads when the credential files on disk changed, and
// reports whether it actually did. The desktop client renews the tokens
// and writes them back; the gateway cannot renew them itself, so the whole
// renewal loop is "don't keep an old copy in memory". The judge uses
// (mtime, size) rather than mtime alone: a same-second rewrite, or a file
// swapped whole while its timestamp is preserved by a sync tool, would slip
// past mtime alone.
func (p *AccountPool) MaybeReload() bool {
	now := p.stamps()
	p.mu.Lock()
	if sameStamps(now, p.seenstamp) {
		p.mu.Unlock()
		return false
	}
	p.seenstamp = now
	p.mu.Unlock()
	p.Reload()
	return true
}

func sameStamps(left, right map[string]stamp) bool {
	if len(left) != len(right) {
		return false
	}
	for name, value := range left {
		if other, ok := right[name]; !ok || other != value {
			return false
		}
	}
	return true
}

// Accounts returns the loaded accounts in load order.
func (p *AccountPool) Accounts() []*Account {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]*Account{}, p.accounts...)
}

// ReadyAccounts is the accounts that can take work, least recently used
// first so the load spreads naturally.
func (p *AccountPool) ReadyAccounts(nowMono, nowWall float64) []*Account {
	alive := []*Account{}
	for _, account := range p.Accounts() {
		if account.Ready(nowMono, nowWall) {
			alive = append(alive, account)
		}
	}
	sort.SliceStable(alive, func(i, j int) bool { return alive[i].LastUsed < alive[j].LastUsed })
	return alive
}

// Pick takes one ready account. preferFP is the session-affinity first
// choice: when it is present and ready it wins, otherwise the least
// recently used account takes the turn. nil means no account can serve
// (the caller answers 503 rather than pretending success).
//
// MaybeReload runs before every pick: one more stat per file compared with
// the cost of a request, and it lets a token the desktop client just
// renewed take effect at once. No TTL cache — the worst case of a cache is
// exactly the 401 this exists to kill.
func (p *AccountPool) Pick(preferFP string, nowMono, nowWall float64) *Account {
	p.MaybeReload()
	p.mu.Lock()
	defer p.mu.Unlock()
	alive := []*Account{}
	for _, account := range p.accounts {
		if account.Ready(nowMono, nowWall) {
			alive = append(alive, account)
		}
	}
	if len(alive) == 0 {
		return nil
	}
	var chosen *Account
	if preferFP != "" {
		for _, account := range alive {
			if account.Fingerprint() == preferFP {
				chosen = account
				break
			}
		}
	}
	if chosen == nil {
		sort.SliceStable(alive, func(i, j int) bool { return alive[i].LastUsed < alive[j].LastUsed })
		chosen = alive[0]
	}
	chosen.LastUsed = nowWall
	return chosen
}

// ByName finds an account by its name.
func (p *AccountPool) ByName(name string) *Account {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, account := range p.accounts {
		if account.Name == name {
			return account
		}
	}
	return nil
}

// ByFingerprint finds an account by its identity fingerprint.
func (p *AccountPool) ByFingerprint(fp string) *Account {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, account := range p.accounts {
		if account.Fingerprint() == fp {
			return account
		}
	}
	return nil
}

// Add takes an account into the pool: the path and the save hook always
// come from the pool, so externally built accounts cannot write into some
// other directory and split the credential from its key.
func (p *AccountPool) Add(account *Account) *Account {
	account.Path = filepath.Join(p.dir, account.Name+".json")
	account.SaveFn = p.saveAccount
	p.mu.Lock()
	kept := make([]*Account, 0, len(p.accounts)+1)
	for _, existing := range p.accounts {
		if existing.Name != account.Name {
			kept = append(kept, existing)
		}
	}
	kept = append(kept, account)
	p.accounts = kept
	p.mu.Unlock()
	account.Save()
	return account
}

// Remove drops an account by name and deletes its file. False when no
// account carries that name.
func (p *AccountPool) Remove(name string) bool {
	p.mu.Lock()
	var target *Account
	kept := []*Account{}
	for _, account := range p.accounts {
		if account.Name == name {
			target = account
			continue
		}
		kept = append(kept, account)
	}
	if target == nil {
		p.mu.Unlock()
		return false
	}
	p.accounts = kept
	p.mu.Unlock()
	if target.Path != "" {
		_ = os.Remove(target.Path)
	}
	return true
}

// Stats is the panel's account list: no cookie values, only names and
// health numbers. token_left_s is nil for a non-JWT credential.
func (p *AccountPool) Stats(nowMono, nowWall float64) []map[string]any {
	out := []map[string]any{}
	for _, account := range p.Accounts() {
		row := account.ToDict()
		delete(row, "cookies")
		names := []string{}
		for key := range account.Cookies {
			names = append(names, key)
		}
		sort.Strings(names)
		row["cookie_names"] = names
		row["ready"] = account.Ready(nowMono, nowWall)
		row["cooldown_left"] = roundRate(account.CooldownLeft(nowMono), 1)
		row["fails"] = account.Fails
		var lastOKAgo any
		if account.LastOK != 0 {
			lastOKAgo = roundRate(nowWall-account.LastOK, 1)
		}
		row["last_ok_ago"] = lastOKAgo
		var tokenLeftAgo any
		if left := account.TokenLeft(nowWall); left != nil {
			tokenLeftAgo = roundRate(*left, 0)
		}
		row["token_left_s"] = tokenLeftAgo
		row["token_stale"] = account.TokenStale(nowWall)
		out = append(out, row)
	}
	return out
}
