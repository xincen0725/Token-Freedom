// Package orca — P8 account-face tests. The identity-fingerprint, sid
// absorption, token-expiry and breaker cases are the disciplines in
// legacy vendor/orca2api/accounts.py lines 199-428; the pool cases
// (pick/maybe_reload/add/remove/stats) are lines 430-626.
package orca_test

import (
	"encoding/base64"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/orca"
)

func jwtFor(t *testing.T, claims map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	seg := base64.RawURLEncoding.EncodeToString(payload)
	return "header." + seg + ".signature"
}

// The fingerprint is derived from identity, not from the rotating session
// credentials: a rotated sid must not change who this account is.
func TestTheFingerprintIgnoresRotatingSessionCredentials(t *testing.T) {
	account := orca.NewAccount("acct-a", map[string]string{
		"access_token": "aaa", "sid": "s1", "ot_session": "o1", "uin": "u1",
	})
	before := account.Fingerprint()
	account.Cookies["sid"] = "s2"
	account.Cookies["access_token"] = "bbb"
	account.Cookies["ot_session"] = "o2"
	if got := account.Fingerprint(); got != before {
		t.Fatalf("fingerprint moved with the session: %s → %s", before, got)
	}
	// A rename IS a different account, and the fingerprint follows the name.
	account.Name = "acct-b"
	if account.Fingerprint() == before {
		t.Fatal("a rename kept the old identity")
	}
}

// With no name the fingerprint falls back to the identity cookies only, so
// a hand-written account file still gets a stable label.
func TestANamelessAccountFingerprintsFromIdentityCookies(t *testing.T) {
	account := orca.NewAccount("", map[string]string{"uin": "u1", "sid": "s1"})
	first := account.Fingerprint()
	account.Cookies["sid"] = "s2"
	if second := account.Fingerprint(); second != first {
		t.Fatalf("the sid leaked into the identity: %s → %s", first, second)
	}
	account.Cookies["uin"] = "u2"
	if third := account.Fingerprint(); third == first {
		t.Fatal("a different identity produced the same label")
	}
}

// AbsorbResponse takes the rotated cookie and reports the change, which is
// what tells the caller to save.
func TestAbsorbResponseTakesTheRotatedCookie(t *testing.T) {
	account := orca.NewAccount("acct-a", map[string]string{"sid": "s1"})
	if account.AbsorbResponse([]string{"sid=s2; Path=/; HttpOnly"}) != true {
		t.Fatal("the rotated sid was not absorbed")
	}
	if account.Cookies["sid"] != "s2" {
		t.Fatalf("sid = %q, want s2", account.Cookies["sid"])
	}
	// The same value again is not a change.
	if account.AbsorbResponse([]string{"sid=s2; Path=/"}) {
		t.Fatal("an unchanged cookie reported a change")
	}
	// A different cookie name is an addition.
	if !account.AbsorbResponse([]string{"ot_sid=x; Path=/"}) {
		t.Fatal("a new cookie was not absorbed")
	}
	if account.Cookies["ot_sid"] != "x" {
		t.Fatalf("ot_sid = %q", account.Cookies["ot_sid"])
	}
}

// A malformed Set-Cookie is skipped, never fatal.
func TestAbsorbResponseSkipsMalformedCookies(t *testing.T) {
	account := orca.NewAccount("acct-a", map[string]string{"sid": "s1"})
	if account.AbsorbResponse([]string{"novalue", "=empty", ""}) {
		t.Fatal("a malformed cookie was treated as a change")
	}
	if account.Cookies["sid"] != "s1" {
		t.Fatal("the jar was corrupted by a malformed cookie")
	}
}

// The bearer is the access token, with ot_session and token as the
// documented fallbacks.
func TestBearerPrefersTheAccessToken(t *testing.T) {
	account := orca.NewAccount("acct-a", map[string]string{
		"token": "t", "ot_session": "o", "access_token": "a",
	})
	if got := account.Bearer(); got != "a" {
		t.Fatalf("bearer = %q, want a", got)
	}
	delete(account.Cookies, "access_token")
	if got := account.Bearer(); got != "o" {
		t.Fatalf("bearer = %q, want the ot_session fallback", got)
	}
	delete(account.Cookies, "ot_session")
	if got := account.Bearer(); got != "t" {
		t.Fatalf("bearer = %q, want the token fallback", got)
	}
	if orca.NewAccount("x", map[string]string{"sid": "s"}).Bearer() != "" {
		t.Fatal("a session-only account reported a bearer")
	}
}

// token_exp reads the JWT payload without verifying it; an unreadable
// token yields nil rather than an error.
func TestTokenExpReadsTheJwtPayload(t *testing.T) {
	account := orca.NewAccount("acct-a", map[string]string{
		"access_token": jwtFor(t, map[string]any{"exp": 1_900_000_000, "sub": "u1"}),
	})
	exp := account.TokenExp()
	if exp == nil || *exp != 1_900_000_000 {
		t.Fatalf("exp = %v, want 1900000000", exp)
	}
	if left := account.TokenLeft(1_800_000_000); left == nil || *left != 100_000_000 {
		t.Fatalf("left = %v, want 1e8", left)
	}
}

// A non-JWT credential has no exp at all — the callers then trust only the
// upstream's own replies (legacy: token_left -> None -> still ready).
func TestANonJwtCredentialHasNoExpiry(t *testing.T) {
	for _, token := range []string{"mmoat_opaque", "a.b", "a.b.c.d", "not base64!!.x.y"} {
		account := orca.NewAccount("acct-a", map[string]string{"access_token": token})
		if exp := account.TokenExp(); exp != nil {
			t.Fatalf("%q produced exp %v", token, *exp)
		}
		if left := account.TokenLeft(1_000); left != nil {
			t.Fatalf("%q produced left %v", token, *left)
		}
		if account.TokenStale(1_000) {
			t.Fatalf("%q was flagged stale with no readable expiry", token)
		}
		if !account.Ready(0, 1_000) {
			t.Fatalf("%q was not ready despite an unreadable expiry", token)
		}
	}
}

// The stale window is the configured warn span: ten minutes by default.
func TestTheStaleWindowIsTenMinutes(t *testing.T) {
	account := orca.NewAccount("acct-a", map[string]string{
		"access_token": jwtFor(t, map[string]any{"exp": 1_000_601}),
	})
	if account.TokenStale(1_000_000) {
		t.Fatal("stale with ten minutes and one second left")
	}
	if !account.TokenStale(1_000_100) {
		t.Fatal("not stale with nine minutes left")
	}
	account.TokenWarnSecs = 60
	if account.TokenStale(1_000_100) {
		t.Fatal("the configured warn span was ignored")
	}
}

// Ready is disabled/cooling/expired in one answer.
func TestReadySaysWhyAnAccountCannotWork(t *testing.T) {
	token := jwtFor(t, map[string]any{"exp": 2_000_000})
	fresh := orca.NewAccount("acct-a", map[string]string{"access_token": token})
	if !fresh.Ready(0, 1_000_000) {
		t.Fatal("a fresh account is not ready")
	}
	disabled := orca.NewAccount("acct-b", map[string]string{"access_token": token})
	disabled.Disabled = true
	if disabled.Ready(0, 1_000_000) {
		t.Fatal("a disabled account is ready")
	}
	cooling := orca.NewAccount("acct-c", map[string]string{"access_token": token})
	cooling.CooldownUntil = 500
	if cooling.Ready(400, 1_000_000) {
		t.Fatal("a cooling account is ready")
	}
	if !cooling.Ready(600, 1_000_000) {
		t.Fatal("an account stays cooling past its span")
	}
	expired := orca.NewAccount("acct-d", map[string]string{"access_token": token})
	if expired.Ready(0, 3_000_000) {
		t.Fatal("an expired account is ready")
	}
}

// A soft failure only cools the account for the spill window and does not
// move the breaker.
func TestASoftFailureOnlyCoolsForTheSpill(t *testing.T) {
	account := orca.NewAccount("acct-a", nil)
	account.OnSoftFailure(1_000, "429")
	if account.Fails != 0 {
		t.Fatalf("fails = %d, want 0 after a soft failure", account.Fails)
	}
	if account.CooldownUntil != 1_000+orca.RetryAfterSpill {
		t.Fatalf("cooldown = %v", account.CooldownUntil)
	}
	if account.Errors != 1 || account.LastError != "429" {
		t.Fatalf("errors=%d last=%q", account.Errors, account.LastError)
	}
}

// Consecutive hard failures double the cooldown up to the six-hour cap, and
// one success clears it. Once fails has reached the threshold every further
// failure doubles again, which is why the cap arrives fast.
func TestHardFailuresDoubleTheCooldownUpToTheCap(t *testing.T) {
	account := orca.NewAccount("acct-a", nil)
	if account.CooldownSpan != orca.BreakerCooldown {
		t.Fatalf("initial span = %v, want %v", account.CooldownSpan, orca.BreakerCooldown)
	}
	// Below the threshold nothing cools and nothing doubles.
	for count := 1; count < orca.BreakerThreshold; count++ {
		account.OnHardFailure(1_000, "502")
		if account.CooldownUntil != 0 || account.CooldownSpan != orca.BreakerCooldown {
			t.Fatalf("failure %d cooled below the threshold: %+v", count, account)
		}
	}
	// The threshold itself cools for the span in force, then doubles it.
	account.OnHardFailure(1_000, "502")
	if account.CooldownUntil != 1_000+orca.BreakerCooldown {
		t.Fatalf("cooldown = %v, want %v", account.CooldownUntil, 1_000+orca.BreakerCooldown)
	}
	if account.CooldownSpan != 2*orca.BreakerCooldown {
		t.Fatalf("span = %v, want %v", account.CooldownSpan, 2*orca.BreakerCooldown)
	}
	// Each further failure doubles again until the ceiling stops it.
	span := account.CooldownSpan
	for round := 0; round < 6; round++ {
		account.OnHardFailure(1_000, "502")
		want := math.Min(orca.BreakerCooldownMax, span*2)
		if account.CooldownSpan != want {
			t.Fatalf("round %d: span = %v, want %v", round, account.CooldownSpan, want)
		}
		if account.CooldownUntil != 1_000+span {
			t.Fatalf("round %d: cooldown = %v, want %v", round, account.CooldownUntil, 1_000+span)
		}
		span = want
	}
	if account.CooldownSpan != orca.BreakerCooldownMax {
		t.Fatalf("span = %v, want the %v ceiling", account.CooldownSpan, orca.BreakerCooldownMax)
	}
	// A success clears the whole breaker.
	account.OnSuccess(2_000, 2_000, 10, 20)
	if account.Fails != 0 || account.CooldownUntil != 0 || account.CooldownSpan != orca.BreakerCooldown {
		t.Fatalf("success did not clear the breaker: %+v", account)
	}
	if account.PromptTokens != 10 || account.CompletionTk != 20 || account.LastOK != 2_000 {
		t.Fatalf("success counters = %d/%d/%v", account.PromptTokens, account.CompletionTk, account.LastOK)
	}
}

// The account file round-trips, and an empty label is not written so an
// upgrade does not churn every file.
func TestTheAccountFileRoundTrips(t *testing.T) {
	account := orca.NewAccount("acct-a", map[string]string{"access_token": "a", "sid": "s"})
	account.Proxy = "http://127.0.0.1:1080"
	account.EgressID = "slot-1"
	account.Disabled = true
	account.Requests = 3
	row := account.ToDict()
	if _, ok := row["label"]; ok {
		t.Fatal("an empty label was written")
	}
	if row["egress_id"] != "slot-1" || row["disabled"] != true {
		t.Fatalf("row = %v", row)
	}
	restored := orca.NewAccount("ignored", nil)
	restored.Apply(row)
	if restored.Proxy != "http://127.0.0.1:1080" || !restored.Disabled || restored.Requests != 3 {
		t.Fatalf("restored = %+v", restored)
	}
	if restored.Cookies["access_token"] != "a" {
		t.Fatalf("cookies = %v", restored.Cookies)
	}
	// A label that IS set survives and is trimmed.
	account.Label = "  me@example.com "
	if account.ToDict()["label"] != "me@example.com" {
		t.Fatalf("label = %v", account.ToDict()["label"])
	}
	// The camelCase spelling is read too.
	camel := orca.NewAccount("x", nil)
	camel.Apply(map[string]any{"egressId": "slot-2"})
	if camel.EgressID != "slot-2" {
		t.Fatalf("egress id = %q", camel.EgressID)
	}
	// A cooldown span below the floor is raised, not trusted.
	span := orca.NewAccount("y", nil)
	span.Apply(map[string]any{"cooldown_span": 5.0})
	if span.CooldownSpan != orca.BreakerCooldown {
		t.Fatalf("span = %v, want the %v floor", span.CooldownSpan, orca.BreakerCooldown)
	}
}

func writeAccountFile(t *testing.T, dir, name string, body map[string]any) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	path := filepath.Join(dir, name+".json")
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	return path
}

// A missing accounts directory is zero accounts, not an error, and reading
// it must not create the directory.
func TestAMissingDirectoryIsZeroAccounts(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "accounts")
	pool := orca.NewAccountPool(dir)
	if len(pool.Accounts()) != 0 {
		t.Fatalf("accounts = %d, want 0", len(pool.Accounts()))
	}
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("reading created the accounts directory")
	}
}

// settings.json is the data root's own config, not an account.
func TestSettingsJsonIsNotAnAccount(t *testing.T) {
	dir := t.TempDir()
	writeAccountFile(t, dir, "acct-a", map[string]any{"cookies": map[string]any{"access_token": "a"}})
	writeAccountFile(t, dir, "settings", map[string]any{"default_rpm": 20})
	pool := orca.NewAccountPool(dir)
	if len(pool.Accounts()) != 1 {
		t.Fatalf("accounts = %d, want 1", len(pool.Accounts()))
	}
	if pool.Accounts()[0].Name != "acct-a" {
		t.Fatalf("name = %q", pool.Accounts()[0].Name)
	}
}

// A file that fails to parse is skipped while the rest still load.
func TestABrokenAccountFileDoesNotStopTheScan(t *testing.T) {
	dir := t.TempDir()
	writeAccountFile(t, dir, "acct-a", map[string]any{"cookies": map[string]any{"access_token": "a"}})
	if err := os.WriteFile(filepath.Join(dir, "broken.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	pool := orca.NewAccountPool(dir)
	if len(pool.Accounts()) != 1 {
		t.Fatalf("accounts = %d, want the one good file", len(pool.Accounts()))
	}
}

// Pick honours the session-affinity fingerprint and otherwise spreads by
// least-recently-used.
func TestPickHonoursAffinityThenLeastRecentlyUsed(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"acct-a", "acct-b"} {
		writeAccountFile(t, dir, name, map[string]any{"cookies": map[string]any{"access_token": "x"}})
	}
	pool := orca.NewAccountPool(dir)
	accounts := pool.Accounts()
	if len(accounts) != 2 {
		t.Fatalf("accounts = %d", len(accounts))
	}
	preferred := accounts[1]
	got := pool.Pick(preferred.Fingerprint(), 0, 1_000)
	if got == nil || got.Name != preferred.Name {
		t.Fatalf("pick = %v, want the affinity account", got)
	}
	// With no preference the least recently used one wins, twice running.
	first := pool.Pick("", 0, 2_000)
	second := pool.Pick("", 0, 3_000)
	if first == nil || second == nil || first.Name == second.Name {
		t.Fatalf("picks = %v / %v, want two different accounts", first, second)
	}
}

// No ready account means nil, never a guess.
func TestPickReturnsNilWhenNothingIsReady(t *testing.T) {
	dir := t.TempDir()
	writeAccountFile(t, dir, "acct-a", map[string]any{
		"cookies": map[string]any{"access_token": "x"}, "disabled": true,
	})
	pool := orca.NewAccountPool(dir)
	if pool.Pick("", 0, 1_000) != nil {
		t.Fatal("a disabled pool still picked an account")
	}
}

// A file the desktop client rewrote is picked up before the next pick.
// The first call after construction always reports a reload: the stamp
// table starts empty and is only filled by a reload, exactly as legacy
// accounts.py:446 leaves _seenstamp empty until the first maybe_reload.
func TestMaybeReloadNoticesARewrittenCredential(t *testing.T) {
	dir := t.TempDir()
	path := writeAccountFile(t, dir, "acct-a", map[string]any{
		"cookies": map[string]any{"access_token": "old"},
	})
	pool := orca.NewAccountPool(dir)
	if !pool.MaybeReload() {
		t.Fatal("the first check did not take the initial stamp")
	}
	if pool.MaybeReload() {
		t.Fatal("an unchanged directory reported a reload")
	}
	// Rewrite with a different size so the stamp cannot collide even on a
	// filesystem with coarse mtime.
	writeAccountFile(t, dir, "acct-a", map[string]any{
		"cookies": map[string]any{"access_token": "a-much-longer-fresh-token"},
	})
	if !pool.MaybeReload() {
		t.Fatal("a rewritten credential was not noticed")
	}
	if got := pool.ByName("acct-a").Cookies["access_token"]; got != "a-much-longer-fresh-token" {
		t.Fatalf("token = %q, want the fresh one", got)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the account file disappeared: %v", err)
	}
}

// Add takes the path and save hook from the pool and writes the file.
func TestAddWritesTheFileAndRemoveDeletesIt(t *testing.T) {
	dir := t.TempDir()
	pool := orca.NewAccountPool(dir)
	account := orca.NewAccount("acct-new", map[string]string{"access_token": "a"})
	pool.Add(account)
	path := filepath.Join(dir, "acct-new.json")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("add did not write: %v", err)
	}
	if pool.ByName("acct-new") == nil {
		t.Fatal("add did not register the account")
	}
	if !pool.Remove("acct-new") {
		t.Fatal("remove reported failure")
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("remove left the file behind")
	}
	if pool.Remove("acct-new") {
		t.Fatal("removing a second time reported success")
	}
}

// A save through the pool's hook is what makes a rotated sid survive a
// restart.
func TestASavedRotationSurvivesAReload(t *testing.T) {
	dir := t.TempDir()
	writeAccountFile(t, dir, "acct-a", map[string]any{
		"cookies": map[string]any{"access_token": "a", "sid": "s1"},
	})
	pool := orca.NewAccountPool(dir)
	account := pool.ByName("acct-a")
	account.AbsorbResponse([]string{"sid=s2; Path=/"})
	fresh := orca.NewAccountPool(dir)
	if got := fresh.ByName("acct-a").Cookies["sid"]; got != "s2" {
		t.Fatalf("sid after reload = %q, want the rotated one", got)
	}
}

// The panel stats never carry a cookie value, only the names.
func TestStatsNameTheCookiesWithoutTheirValues(t *testing.T) {
	dir := t.TempDir()
	writeAccountFile(t, dir, "acct-a", map[string]any{
		"cookies": map[string]any{"access_token": "secret-token", "sid": "secret-sid"},
		"label":   "me@example.com",
	})
	pool := orca.NewAccountPool(dir)
	rows := pool.Stats(0, 1_000)
	if len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
	row := rows[0]
	if _, ok := row["cookies"]; ok {
		t.Fatal("the stats carry the cookie values")
	}
	names, ok := row["cookie_names"].([]string)
	if !ok || len(names) != 2 || names[0] != "access_token" || names[1] != "sid" {
		t.Fatalf("cookie_names = %v", row["cookie_names"])
	}
	if row["ready"] != true {
		t.Fatalf("ready = %v", row["ready"])
	}
	if row["token_left_s"] != nil {
		t.Fatalf("token_left_s = %v, want nil for a non-JWT", row["token_left_s"])
	}
	encoded, _ := json.Marshal(row)
	for _, secret := range []string{"secret-token", "secret-sid"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("the stats leaked %q", secret)
		}
	}
}

// api_keys.txt sits beside the accounts directory, not inside it.
func TestAPIKeysReadFromTheDataRoot(t *testing.T) {
	root := t.TempDir()
	accounts := filepath.Join(root, "accounts")
	if err := os.MkdirAll(accounts, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	body := "# a comment\nkey-one\n\nkey-two\n"
	if err := os.WriteFile(filepath.Join(root, "api_keys.txt"), []byte(body), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	pool := orca.NewAccountPool(accounts)
	keys := pool.APIKeys()
	if len(keys) != 2 || keys[0] != "key-one" || keys[1] != "key-two" {
		t.Fatalf("keys = %v", keys)
	}
	if len(orca.NewAccountPool(t.TempDir()).APIKeys()) != 0 {
		t.Fatal("a missing api_keys.txt did not read as empty")
	}
}
