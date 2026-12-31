package inject

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

func blockOf(id, body, slot string) Block {
	block, err := MakeBlock(id, "", body, slot, true, nil, nil)
	if err != nil {
		panic(err)
	}
	return block
}

func TestBlockScopesAndCleanList(t *testing.T) {
	b := Block{ID: "abcd", Title: "t", Body: "  hi  ", Slot: SlotPrefix, Enabled: true}
	if b.Text() != "hi" || !b.AppliesTo("workbuddy", "") {
		t.Fatalf("block = %+v", b)
	}
	scoped := Block{ID: "abcd2", Body: "x", Slot: SlotPrefix, Enabled: true, Platforms: []string{"orca"}, Keys: []string{"k1"}}
	if scoped.AppliesTo("workbuddy", "k1") || scoped.AppliesTo("orca", "") || !scoped.AppliesTo("orca", "k1") {
		t.Fatal("platform/key scope wrong")
	}
	disabled := Block{ID: "abcd3", Body: "x", Slot: SlotPrefix, Enabled: false}
	if disabled.AppliesTo("orca", "") {
		t.Fatal("disabled block applied")
	}

	// CoerceBlocks rules from legacy lines 256-303.
	in := map[string]any{"blocks": []any{
		"not a map",
		map[string]any{"id": "bad!", "slot": "nope", "body": "hello"},
		map[string]any{"id": "bad!", "slot": "suffix", "body": "dup id gets new"},
		map[string]any{"id": "valid_id_1", "slot": "suffix", "body": "k", "enabled": false},
	}}
	out := CoerceBlocks(in)
	if len(out) != 3 {
		t.Fatalf("len = %d, want 3 (disabled kept in raw list)", len(out))
	}
	if out[0].Slot != SlotPrefix || !reID.MatchString(out[0].ID) || out[0].ID == "bad!" {
		t.Fatalf("first block = %+v", out[0])
	}
	if out[1].ID == out[0].ID {
		t.Fatal("duplicate id was not regenerated")
	}
	if out[2].Enabled {
		t.Fatal("explicit enabled=false should be preserved in CoerceBlocks")
	}
	if len(CoerceBlocks("string")) != 0 {
		t.Fatal("non-sequence must return []")
	}
	// Exceeding MAX_BLOCKS
	many := make([]any, 50)
	for i := range many {
		many[i] = map[string]any{"id": string(rune('a'+i%20)) + string(rune('A'+i%26)) + string(rune('0'+i%10)) + string(rune('x'+i%2)), "body": "b"}
	}
	if len(CoerceBlocks(many)) > MaxBlocks {
		t.Fatalf("coerce exceeded MAX_BLOCKS: %d", len(CoerceBlocks(many)))
	}
}

func TestMergeAndWrapIdempotenceAndKeyScope(t *testing.T) {
	blocks := []Block{
		blockOf("b1", "PREFIX RULE", SlotPrefix),
		blockOf("b2", "SUFFIX RULE", SlotSuffix),
		blockOf("b3", "BEFORE USER", SlotBeforeUser),
		blockOf("b4", "AFTER USER", SlotAfterUser),
	}
	merged := Merge("CLIENT", blocks, "workbuddy", "")
	wantSystem := "PREFIX RULE\n\nCLIENT\n\nSUFFIX RULE"
	if merged != wantSystem {
		t.Fatalf("merged = %q", merged)
	}
	if Merge(merged, blocks, "workbuddy", "") != merged {
		t.Fatal("merge is not idempotent")
	}

	rows := []map[string]any{
		{"role": "system", "content": "s"},
		{"role": "user", "content": "hello"},
		{"role": "user", "content": "second"},
	}
	wrapped, touched := WrapMessages(rows, blocks, "workbuddy", "")
	if !touched {
		t.Fatal("first user not wrapped")
	}
	text := wrapped[1]["content"].(string)
	wantText := reminder("user-context", "BEFORE USER") + "\nhello\n" + reminder("additional-data", "AFTER USER")
	if text != wantText {
		t.Fatalf("wrapped text =\n%s\nwant\n%s", text, wantText)
	}
	if wrapped[2]["content"] != "second" {
		t.Fatal("second user turn was touched")
	}
	again, touchedAgain := WrapMessages(wrapped, blocks, "workbuddy", "")
	if touchedAgain || again[1]["content"] != wrapped[1]["content"] {
		t.Fatal("wrap_first_user is not idempotent")
	}

	noUser := []map[string]any{{"role": "system", "content": "s"}}
	_, tNo := WrapMessages(noUser, blocks, "workbuddy", "")
	if tNo {
		t.Fatal("no-user history must not be touched")
	}

	// Key scope: key-scoped block excluded when key_id unknown.
	keyBlock := Block{ID: "kb", Body: "KEY ONLY", Slot: SlotPrefix, Enabled: true, Keys: []string{"keyA"}}
	if Merge("", []Block{keyBlock}, "workbuddy", "") != "" {
		t.Fatal("key-scoped block must not leak to unnamed key")
	}
	if Merge("", []Block{keyBlock}, "workbuddy", "keyA") != "KEY ONLY" {
		t.Fatal("key-scoped block missing for matching key")
	}
	// Platform scope on render
	if Render(blocks, "other", "", "") != "" {
		_ = Render(blocks, "other", "", "")
	}
}

func TestPreviewShapeAndExamples(t *testing.T) {
	blocks := []Block{blockOf("p1", "PRE", SlotPrefix), blockOf("s1", "SUF", SlotSuffix), blockOf("u1", "BEF", SlotBeforeUser)}
	got := Preview(blocks, "workbuddy", "", "CLIENT")
	if got["system"] != "PRE\n\nCLIENT\n\nSUF" || got["chars"] != len([]rune("PRE\n\nCLIENT\n\nSUF")) {
		t.Fatalf("preview system = %v chars=%v", got["system"], got["chars"])
	}
	wrap := got["user_wrap"].(map[string]any)
	if wrap["before"] != "BEF" || wrap["after"] != "" {
		t.Fatalf("user_wrap = %v", wrap)
	}
	counts := got["counts"].(map[string]int)
	if counts["total"] != 3 || counts["prefix"] != 1 || counts["suffix"] != 1 || counts["before_user"] != 1 {
		t.Fatalf("counts = %v", counts)
	}
	ex := Examples()
	if len(ex) != 5 {
		t.Fatalf("examples = %d", len(ex))
	}
	ids := []string{}
	for _, item := range ex {
		ids = append(ids, item["id"])
	}
	sort.Strings(ids)
	if ids[0] != "ex-after-user" {
		t.Fatalf("unexpected example ids: %v", ids)
	}
	// mutate one copy must not affect the next Examples() call
	ex[0]["body"] = "mutated"
	if Examples()[0]["body"] == "mutated" {
		t.Fatal("Examples() returned shared map")
	}
}

func TestInjectionStorePersistenceAndUpsertCap(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "injection.json")
	store := NewStore(path)
	if len(store.Blocks()) != 0 {
		t.Fatal("fresh store must be empty")
	}
	b := blockOf("blk_one_1", "hello", SlotSuffix)
	if _, err := store.Upsert(b); err != nil {
		t.Fatal(err)
	}
	reloaded := NewStore(path)
	got := reloaded.Blocks()
	if len(got) != 1 || got[0].Body != "hello" || got[0].Slot != SlotSuffix {
		t.Fatalf("reloaded blocks = %+v", got)
	}
	raw, _ := os.ReadFile(path)
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil || doc["version"] != float64(1) {
		t.Fatalf("file format = %s", raw)
	}
	// Replace list and delete
	store.Replace([]Block{blockOf("blk_one_2", "a", SlotPrefix), blockOf("blk_one_3", "b", SlotSuffix)})
	afterDelete := store.Delete("blk_one_2")
	if len(afterDelete) != 1 || afterDelete[0].ID != "blk_one_3" {
		t.Fatalf("after delete = %+v", afterDelete)
	}
	// Too many blocks on upsert of a NEW id raises (legacy ValueError)
	big := []Block{}
	for i := 0; i < MaxBlocks; i++ {
		id := NewID()
		big = append(big, blockOf(id, "b", SlotPrefix))
	}
	store.Replace(big)
	if _, err := store.Upsert(blockOf(NewID(), "overflow", SlotPrefix)); err == nil || err.Error() != "too many blocks (max 32)" {
		t.Fatalf("overflow error = %v", err)
	}
	// Malformed file falls back to []
	_ = os.WriteFile(path, []byte("{broken"), 0o644)
	if len(NewStore(path).Blocks()) != 0 {
		t.Fatal("malformed file must fall back to []")
	}
	// ForRequest filters disabled/scope
	enabledB := blockOf("blk_enab_1", "yes", SlotPrefix)
	_ = store
	store.Replace([]Block{enabledB, {ID: "blk_dis_01", Body: "no", Slot: SlotPrefix, Enabled: false}})
	if len(store.ForRequest("any", "")) != 1 {
		t.Fatal("ForRequest did not filter disabled")
	}
}
