package egress_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/egress"
)

// Spec validation (legacy test_egress.py:33-66 area).

func TestDirectIsReserved(t *testing.T) {
	if _, err := egress.NewSpec("direct", "", ""); err == nil {
		t.Error("direct id must be reserved")
	}
}

func TestProxyAndLocalAddressAreExclusive(t *testing.T) {
	if _, err := egress.NewSpec("both", "http://127.0.0.1:7890", "10.0.0.2"); err == nil {
		t.Error("proxy + local_address must be rejected")
	}
}

func TestBadProxySchemeIsRejected(t *testing.T) {
	if _, err := egress.NewSpec("ftp", "ftp://127.0.0.1:21", ""); err == nil {
		t.Error("ftp scheme must be rejected")
	}
}

func TestLocalAddressMustBeAnIP(t *testing.T) {
	if _, err := egress.NewSpec("nic", "", "not-an-ip"); err == nil {
		t.Error("non-IP local address must be rejected")
	}
}

func TestProxyCredentialsAreRedacted(t *testing.T) {
	if got := egress.Redact("http://user:pw@127.0.0.1:7890"); got != "http://***@127.0.0.1:7890" {
		t.Errorf("redact = %q", got)
	}
	if got := egress.Redact(""); got != "" {
		t.Errorf("empty redact = %q", got)
	}
	if strings.Contains(egress.Redact("http://user:pw@127.0.0.1:7890"), "pw") {
		t.Error("credential leaked")
	}
}

func TestAccountFileReadsBothSpellings(t *testing.T) {
	if slot, _ := egress.AccountEgress(map[string]any{"egress_id": "hk"}); slot != "hk" {
		t.Errorf("egress_id = %q", slot)
	}
	if slot, _ := egress.AccountEgress(map[string]any{"egressId": "hk"}); slot != "hk" {
		t.Errorf("egressId = %q", slot)
	}
	if slot, proxy := egress.AccountEgress(map[string]any{"proxy": "http://127.0.0.1:1080"}); slot != "" || proxy != "http://127.0.0.1:1080" {
		t.Errorf("proxy-only = (%q, %q)", slot, proxy)
	}
	if slot, proxy := egress.AccountEgress(map[string]any{}); slot != "" || proxy != "" {
		t.Errorf("empty = (%q, %q)", slot, proxy)
	}
}

// Pool resolution (legacy test_egress.py:79-127).

func TestUndeclaredSlotIsRefusedNotFallenBack(t *testing.T) {
	pool := egress.NewPool()
	_, err := pool.Resolve("hk", "")
	if err == nil || !strings.Contains(err.Error(), "refusing to fall back to direct") {
		t.Errorf("err = %v", err)
	}
}

func TestDisabledSlotIsRefused(t *testing.T) {
	pool := egress.NewPool()
	spec, _ := egress.NewSpec("hk", "http://127.0.0.1:7890", "", egress.WithEnabled(false))
	if err := pool.AddSpec(spec); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Resolve("hk", ""); err == nil {
		t.Error("disabled slot must be refused")
	}
}

func TestInlineProxyWinsOverSlot(t *testing.T) {
	pool := egress.NewPool()
	spec, _ := egress.NewSpec("hk", "http://127.0.0.1:7890", "")
	pool.AddSpec(spec)
	got, err := pool.Resolve("hk", "http://127.0.0.1:1081")
	if err != nil {
		t.Fatal(err)
	}
	if got.Proxy != "http://127.0.0.1:1081" || got.ID != "hk" {
		t.Errorf("spec = %+v", got)
	}
}

func TestNoDeclarationMeansDirect(t *testing.T) {
	pool := egress.NewPool()
	spec, err := pool.Resolve("", "")
	if err != nil || !spec.IsDirect() {
		t.Errorf("resolve = %+v, err = %v", spec, err)
	}
}

func TestDefaultDirectIsANormalState(t *testing.T) {
	pool := egress.NewPool()
	if problems := pool.ValidateAccounts([]egress.AccountExit{{}}); len(problems) != 0 {
		t.Errorf("problems = %v", problems)
	}
	rows := pool.Describe()
	if rows[0]["id"] != egress.DIRECT || rows[0]["direct"] != true {
		t.Errorf("rows[0] = %v", rows[0])
	}
}

func TestDuplicateSlotIDsAreRefused(t *testing.T) {
	pool := egress.NewPool()
	spec, _ := egress.NewSpec("hk", "http://127.0.0.1:7890", "")
	if err := pool.AddSpec(spec); err != nil {
		t.Fatal(err)
	}
	if err := pool.AddSpec(spec); err == nil {
		t.Error("duplicate id must be refused")
	}
}

func TestValidateAccountsReportsBrokenExits(t *testing.T) {
	pool := egress.NewPool()
	problems := pool.ValidateAccounts([]egress.AccountExit{{EgressID: "hk", Name: "u1"}})
	if len(problems) != 1 || !strings.Contains(problems[0], "u1") {
		t.Errorf("problems = %v", problems)
	}
	clean := pool.ValidateAccounts([]egress.AccountExit{{Name: "u2"}})
	if len(clean) != 0 {
		t.Errorf("direct account must pass: %v", clean)
	}
}

// Container semantics.

func TestSubscriptionContainerIsReported(t *testing.T) {
	pool := egress.NewPool()
	spec, _ := egress.NewSpec("pool", "", "", egress.WithSubscription([]string{"https://x"}))
	pool.AddSpec(spec)
	if !pool.IsContainer("pool") {
		t.Error("container must be detected")
	}
	_, err := pool.Resolve("pool", "")
	if err == nil || !strings.Contains(err.Error(), "subscription container") {
		t.Errorf("err = %v", err)
	}
}

func TestRemovingContainerDropsChildren(t *testing.T) {
	pool := egress.NewPool()
	container, _ := egress.NewSpec("pool", "", "", egress.WithSubscription([]string{"https://x"}))
	pool.AddSpec(container)
	child, _ := egress.NewSpec("pool#1", "http://127.0.0.1:1080", "", egress.WithParent("pool"), egress.WithOrigin("runtime"))
	pool.AddSpec(child)
	ok, err := pool.Remove("pool")
	if err != nil || !ok {
		t.Fatalf("remove = %v, %v", ok, err)
	}
	if _, ok := pool.Get("pool#1"); ok {
		t.Error("child must go with its container")
	}
}

func TestConfigSlotCannotBeReplacedOrRemoved(t *testing.T) {
	pool := egress.NewPool()
	spec, _ := egress.NewSpec("cfg", "http://127.0.0.1:7890", "")
	pool.AddSpec(spec) // Origin defaults to "" -> treat as config by default? No: Origin empty means runtime-safe.
	// Add an explicit config-origin slot.
	cfg, _ := egress.NewSpec("cfg2", "http://127.0.0.1:7890", "", egress.WithOrigin("config"))
	pool.AddSpec(cfg)
	if _, err := pool.Upsert(cfg); err == nil {
		t.Error("config slot must not be replaceable")
	}
	if _, err := pool.Remove("cfg2"); err == nil {
		t.Error("config slot must not be removable")
	}
}

func TestOrderExitsRecentlyProvenFirst(t *testing.T) {
	pool := egress.NewPool()
	a, _ := egress.NewSpec("a", "http://127.0.0.1:1080", "")
	b, _ := egress.NewSpec("b", "http://127.0.0.1:1081", "")
	nowA := 10.0
	nowB := 20.0
	pool.PushReady(a, &nowA)
	pool.PushReady(b, &nowB)
	ordered := pool.OrderExits([]egress.EgressSpec{a, b})
	if ordered[0].ID != "b" {
		t.Errorf("recently-proven must come first: %v", ordered[0].ID)
	}
	if pool.TreatedAt(a) != 10.0 || pool.TreatedAt(b) != 20.0 {
		t.Error("stamps must be readable")
	}
}

// Binding (legacy test_egress_bind.py).

func mustSpec(t *testing.T, id, proxy string, opts ...egress.SpecOption) egress.EgressSpec {
	t.Helper()
	spec, err := egress.NewSpec(id, proxy, "", opts...)
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

func testPool(t *testing.T) *egress.Pool {
	t.Helper()
	pool := egress.NewPool()
	pool.AddSpec(mustSpec(t, "sg-01", "http://127.0.0.1:7890"))
	pool.AddSpec(mustSpec(t, "off-01", "http://127.0.0.1:7891", egress.WithEnabled(false)))
	return pool
}

func writeAccount(t *testing.T, dir, uid string, extra map[string]any) string {
	t.Helper()
	payload := map[string]any{"uid": uid, "access_token": "secret"}
	for k, v := range extra {
		payload[k] = v
	}
	raw, _ := jsonMarshal(payload)
	path := filepath.Join(dir, uid+".json")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTheFileNamedAfterTheUIDWins(t *testing.T) {
	dir := t.TempDir()
	writeAccount(t, dir, "alice", nil)
	writeAccount(t, dir, "bob", nil)
	found, ok := egress.FindAccountFile(dir, "bob")
	if !ok || filepath.Base(found) != "bob.json" {
		t.Errorf("found = %q, %v", found, ok)
	}
}

func TestARenamedFileIsFoundByContent(t *testing.T) {
	dir := t.TempDir()
	raw, _ := jsonMarshal(map[string]any{"uid": "carol"})
	path := filepath.Join(dir, "renamed.json")
	os.WriteFile(path, raw, 0o644)
	found, ok := egress.FindAccountFile(dir, "carol")
	if !ok || found != path {
		t.Errorf("found = %q, %v", found, ok)
	}
}

func TestAFilePathArgumentUsesItsDirectory(t *testing.T) {
	dir := t.TempDir()
	writeAccount(t, dir, "dave", nil)
	found, ok := egress.FindAccountFile(filepath.Join(dir, "accounts.json"), "dave")
	if !ok || filepath.Base(found) != "dave.json" {
		t.Errorf("found = %q, %v", found, ok)
	}
}

func TestADBPathAlsoTriesTheMigratedDirectory(t *testing.T) {
	dir := t.TempDir()
	migrated := filepath.Join(dir, "store_accounts")
	os.MkdirAll(migrated, 0o755)
	writeAccount(t, migrated, "erin", nil)
	found, ok := egress.FindAccountFile(filepath.Join(dir, "store.db"), "erin")
	if !ok || filepath.Base(found) != "erin.json" {
		t.Errorf("found = %q, %v", found, ok)
	}
}

func TestAnUnknownUIDFindsNothing(t *testing.T) {
	dir := t.TempDir()
	writeAccount(t, dir, "frank", nil)
	if _, ok := egress.FindAccountFile(dir, "nobody"); ok {
		t.Error("unknown uid must find nothing")
	}
}

func TestABrokenFileDoesNotStopTheScan(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "broken.json"), []byte("{not json"), 0o644)
	writeAccount(t, dir, "grace", nil)
	found, ok := egress.FindAccountFile(dir, "grace")
	if !ok || filepath.Base(found) != "grace.json" {
		t.Errorf("found = %q, %v", found, ok)
	}
}

func TestBindingWritesTheSlotIntoTheAccountFile(t *testing.T) {
	dir := t.TempDir()
	path := writeAccount(t, dir, "alice", nil)
	result, err := egress.BindAccount(dir, "alice", "sg-01", testPool(t))
	if err != nil || result["egress_id"] != "sg-01" {
		t.Fatalf("result = %v, err = %v", result, err)
	}
	raw, _ := os.ReadFile(path)
	var stored map[string]any
	jsonUnmarshal(t, raw, &stored)
	if stored["egress_id"] != "sg-01" || stored["access_token"] != "secret" {
		t.Errorf("stored = %v", stored)
	}
}

func TestAnUnknownSlotIsRefusedBeforeWriting(t *testing.T) {
	dir := t.TempDir()
	path := writeAccount(t, dir, "alice", nil)
	_, err := egress.BindAccount(dir, "alice", "typo-slot", testPool(t))
	if err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("err = %v", err)
	}
	raw, _ := os.ReadFile(path)
	var stored map[string]any
	jsonUnmarshal(t, raw, &stored)
	if _, ok := stored["egress_id"]; ok {
		t.Error("no write must happen on refusal")
	}
}

func TestADisabledSlotIsRefused(t *testing.T) {
	dir := t.TempDir()
	writeAccount(t, dir, "alice", nil)
	_, err := egress.BindAccount(dir, "alice", "off-01", testPool(t))
	if err == nil || !strings.Contains(err.Error(), "停用") {
		t.Errorf("err = %v", err)
	}
}

func TestDirectClearsTheBinding(t *testing.T) {
	dir := t.TempDir()
	path := writeAccount(t, dir, "alice", map[string]any{"egress_id": "sg-01"})
	result, err := egress.BindAccount(dir, "alice", "direct", testPool(t))
	if err != nil || result["egress_id"] != "" {
		t.Fatalf("result = %v, err = %v", result, err)
	}
	raw, _ := os.ReadFile(path)
	var stored map[string]any
	jsonUnmarshal(t, raw, &stored)
	if _, ok := stored["egress_id"]; ok {
		t.Error("direct must clear egress_id")
	}
}

func TestDirectClearsTheCamelCaseSpellingToo(t *testing.T) {
	dir := t.TempDir()
	path := writeAccount(t, dir, "alice", map[string]any{"egressId": "sg-01"})
	if _, err := egress.BindAccount(dir, "alice", "", testPool(t)); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	var stored map[string]any
	jsonUnmarshal(t, raw, &stored)
	if _, ok := stored["egressId"]; ok {
		t.Error("direct must clear egressId too")
	}
}

func TestAMissingAccountFileIsReported(t *testing.T) {
	dir := t.TempDir()
	_, err := egress.BindAccount(dir, "ghost", "sg-01", testPool(t))
	if err == nil || !strings.Contains(err.Error(), "找不到账号") {
		t.Errorf("err = %v", err)
	}
}

func TestTheWriteLeavesNoTempFileBehind(t *testing.T) {
	dir := t.TempDir()
	writeAccount(t, dir, "alice", nil)
	if _, err := egress.BindAccount(dir, "alice", "sg-01", testPool(t)); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Errorf("leftover temp: %s", entry.Name())
		}
	}
}

func TestAnUnreadableAccountFileIsReported(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "alice.json"), []byte("{not json"), 0o644)
	_, err := egress.BindAccount(dir, "alice", "sg-01", testPool(t))
	// The renamed-content scan would skip it, so the fast path returns the
	// file and the failure surfaces at read time.
	if err == nil {
		t.Error("parse failure must surface")
	}
}

// Slot store (legacy test_egress_slots.py).

func TestRuntimeSlotsRoundTripThroughDisk(t *testing.T) {
	dir := t.TempDir()
	store := egress.NewSlotStore(filepath.Join(dir, "egress_slots.json"))
	runtime, _ := egress.NewSpec("rt", "http://127.0.0.1:7890", "", egress.WithOrigin("runtime"))
	config, _ := egress.NewSpec("cfg", "http://127.0.0.1:7891", "", egress.WithOrigin("config"))
	if err := store.Save([]egress.EgressSpec{runtime, config}); err != nil {
		t.Fatal(err)
	}
	loaded := store.Load()
	if len(loaded) != 1 || loaded[0].ID != "rt" {
		t.Errorf("loaded = %v", loaded)
	}
	if store.Describe()["count"] != 1 {
		t.Errorf("describe = %v", store.Describe())
	}
}

func TestAMalformedRowIsSkippedNotFatal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "egress_slots.json")
	raw := `{"slots": [{"id": "bad", "proxy": "ftp://x:1"}, {"id": "good", "proxy": "http://127.0.0.1:7890"}]}`
	os.WriteFile(path, []byte(raw), 0o644)
	loaded := egress.NewSlotStore(path).Load()
	if len(loaded) != 1 || loaded[0].ID != "good" {
		t.Errorf("loaded = %v", loaded)
	}
}

func TestAMissingFileIsAnEmptyList(t *testing.T) {
	dir := t.TempDir()
	loaded := egress.NewSlotStore(filepath.Join(dir, "nope.json")).Load()
	if len(loaded) != 0 {
		t.Errorf("loaded = %v", loaded)
	}
}

func TestABrokenFileIsAnEmptyList(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "egress_slots.json")
	os.WriteFile(path, []byte("{broken"), 0o644)
	loaded := egress.NewSlotStore(path).Load()
	if len(loaded) != 0 {
		t.Errorf("loaded = %v", loaded)
	}
}

func TestARestartRestoresTheSlot(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "egress_slots.json")
	store := egress.NewSlotStore(path)
	spec, _ := egress.NewSpec("rt", "http://127.0.0.1:7890", "", egress.WithOrigin("runtime"))
	store.Save([]egress.EgressSpec{spec})
	reloaded := egress.NewSlotStore(path).Load()
	if len(reloaded) != 1 || reloaded[0].ID != "rt" || reloaded[0].Origin != "runtime" {
		t.Errorf("reloaded = %v", reloaded)
	}
}

// ExtractIP (legacy _extract_ip).

func TestExtractIPShapes(t *testing.T) {
	if got := egress.ExtractIP(""); got != "" {
		t.Errorf("empty = %q", got)
	}
	if got := egress.ExtractIP(`{"ip":"1.2.3.4","other":1}`); got != "1.2.3.4" {
		t.Errorf("json ip = %q", got)
	}
	if got := egress.ExtractIP(`{"origin":"5.6.7.8"}`); got != "5.6.7.8" {
		t.Errorf("json origin = %q", got)
	}
	if got := egress.ExtractIP("当前 IP：240e:1234::1 来自于：中国 福建"); !strings.HasPrefix(got, "240e:") {
		t.Errorf("prose ipv6 = %q", got)
	}
	if got := egress.ExtractIP("hello world"); got != "hello world" {
		t.Errorf("fallback = %q", got)
	}
}
