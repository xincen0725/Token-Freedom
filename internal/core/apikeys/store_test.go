package apikeys

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCreateAndMatch(t *testing.T) {
	store := NewKeyStore(filepath.Join(t.TempDir(), "api_keys.json"))
	key := store.Create("家里电脑")
	if !strings.HasPrefix(key.Key, Prefix) {
		t.Fatalf("key = %q, want prefix %q", key.Key, Prefix)
	}
	if len(key.ID) != 12 {
		t.Fatalf("id = %q, want 12 hex chars", key.ID)
	}
	if len([]rune(key.Key)) != 36 {
		t.Fatalf("key length = %d, want hub- + 32 base64url chars", len([]rune(key.Key)))
	}
	if store.Matches(key.Key) == nil {
		t.Fatal("created key did not match")
	}
	if store.Matches("wrong") != nil || store.Matches("") != nil {
		t.Fatal("wrong/empty token matched")
	}
}

func TestPlaintextIsHiddenAfterCreation(t *testing.T) {
	store := NewKeyStore(filepath.Join(t.TempDir(), "api_keys.json"))
	key := store.Create("x")
	masked := key.ToDict(false)
	if _, present := masked["key"]; present {
		t.Fatalf("masked dict leaked key: %v", masked)
	}
	if got := masked["masked"].(string); !strings.HasPrefix(got, key.Key[:8]) {
		t.Fatalf("masked = %q, want prefix %q", got, key.Key[:8])
	}
	revealed := key.ToDict(true)
	if revealed["key"] != key.Key {
		t.Fatalf("reveal key = %v, want %q", revealed["key"], key.Key)
	}
}

func TestMaskedShortAndEllipsis(t *testing.T) {
	if got := (APIKey{Key: "short"}).Masked(); got != "short" {
		t.Fatalf("short masked = %q", got)
	}
	if got := (APIKey{Key: "123456789012"}).Masked(); got != "123456789012" {
		t.Fatalf("12-char masked = %q", got)
	}
	got := (APIKey{Key: "hub-abcdefghijkl"}).Masked()
	want := "hub-abcd…ijkl"
	if got != want || !utf8.ValidString(got) {
		t.Fatalf("masked = %q, want %q", got, want)
	}
}

func TestKeysSurviveAReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api_keys.json")
	key := NewKeyStore(path).Create("持久化")
	again := NewKeyStore(path)
	list := again.List()
	if len(list) != 1 || list[0].ID != key.ID {
		t.Fatalf("reloaded list = %+v, want id %q", list, key.ID)
	}
	if again.Matches(key.Key) == nil {
		t.Fatal("reloaded key did not match")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "持久化") || strings.Contains(string(raw), `\u`+"6301") {
		t.Fatalf("saved json should keep non-ASCII text raw (ensure_ascii=False): %s", raw)
	}
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("saved json invalid: %v", err)
	}
	if len(rows) != 1 || rows[0]["key"] != key.Key {
		t.Fatalf("saved rows = %v", rows)
	}
}

func TestRevokeStopsMatching(t *testing.T) {
	store := NewKeyStore(filepath.Join(t.TempDir(), "api_keys.json"))
	key := store.Create("临时")
	if !store.Revoke(key.ID) {
		t.Fatal("revoke returned false")
	}
	if store.Matches(key.Key) != nil {
		t.Fatal("revoked key still matches")
	}
	if store.Revoke("nope") {
		t.Fatal("revoke missing id returned true")
	}
}

func TestLabelsAreTrimmedAndDefaulted(t *testing.T) {
	store := NewKeyStore(filepath.Join(t.TempDir(), "api_keys.json"))
	if got := store.Create("  spaced  ").Label; got != "spaced" {
		t.Fatalf("trimmed label = %q", got)
	}
	if got := store.Create("   ").Label; got != "未命名" {
		t.Fatalf("blank label = %q, want 未命名", got)
	}
	if got := store.Create("").Label; got != "未命名" {
		t.Fatalf("empty label = %q, want 未命名", got)
	}
}

func TestLoadToleratesJunkAndMissingDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api_keys.json")
	raw := `[
		"junk",
		{"id":"nokey"},
		{"key":""},
		{"id":"","label":"","key":"kk","created_at":"5","enabled":false},
		{"key":"hub-xyz"},
		{"id":"keep","label":"持久化","key":"hub-长期","created_at":12.5,"enabled":true}
	]`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	store := NewKeyStore(path)
	list := store.List()
	if len(list) != 3 {
		t.Fatalf("loaded %d keys, want 3: %+v", len(list), list)
	}
	if len(list[0].ID) != 12 || list[0].Label != "" || list[0].CreatedAt != 5 || list[0].Enabled {
		t.Fatalf("second fixture = %+v", list[0])
	}
	if store.Matches("kk") != nil {
		t.Fatal("disabled loaded key matched")
	}
	if list[1].Label != "" || list[1].CreatedAt != 0 || !list[1].Enabled || len(list[1].ID) != 12 {
		t.Fatalf("defaults fixture = %+v", list[1])
	}
	if list[2].ID != "keep" || list[2].Label != "持久化" || list[2].CreatedAt != 12.5 || !list[2].Enabled {
		t.Fatalf("full fixture = %+v", list[2])
	}
	if store.Matches("hub-长期") == nil {
		t.Fatal("enabled loaded key did not match")
	}

	for _, bad := range []string{`{"not":"a list"}`, `not json`, `[]`} {
		other := filepath.Join(t.TempDir(), "api_keys.json")
		if err := os.WriteFile(other, []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := NewKeyStore(other).List(); len(got) != 0 {
			t.Fatalf("%s loaded %d keys, want 0", bad, len(got))
		}
	}
}
