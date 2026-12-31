package accountadmin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSafeStemAndCheckedPathAndTrash(t *testing.T) {
	if _, err := SafeStem("../../etc/passwd"); err != nil {
		t.Fatal(err)
	}
	stem, err := SafeStem("a..b/c")
	if err != nil || strings.Contains(stem, "..") || strings.Contains(stem, "/") {
		t.Fatalf("stem = %q err=%v", stem, err)
	}
	if _, err := SafeStem("   "); err == nil {
		t.Fatal("blank stem must error")
	}
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "other.json")
	if err := os.WriteFile(outside, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckedPath(outside, dir, "x"); err == nil || !strings.Contains(err.Error(), "resolves outside") {
		t.Fatalf("outside error = %v", err)
	}
	if _, err := CheckedPath("", dir, "x"); err == nil || !strings.Contains(err.Error(), "has no backing file") {
		t.Fatalf("nil path error = %v", err)
	}
	live := filepath.Join(dir, "a.json")
	if err := WriteJSONAtomic(live, map[string]any{"enabled": true}); err != nil {
		t.Fatal(err)
	}
	checked, err := CheckedPath(live, dir, "a")
	if err != nil {
		t.Fatal(err)
	}
	dest, err := Trash(checked, dir, "a")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dest, filepath.Join("trash")) {
		t.Fatalf("trash path = %s", dest)
	}
	if _, err := os.Stat(live); !os.IsNotExist(err) {
		t.Fatal("source not moved")
	}
}
