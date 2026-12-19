package consoleweb

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

// TestPageFromJoinsByteIdentically checks the pure join against the three
// split blocks on disk: any drift in the wrapper or the block boundaries
// shows up as a SHA256 mismatch with the file written at split time.
func TestPageFromJoinsByteIdentically(t *testing.T) {
	root := repoRoot(t)
	head := readBlock(t, filepath.Join(root, "web", "templates", "head.html"))
	body := readBlock(t, filepath.Join(root, "web", "templates", "body.html"))
	js := readBlock(t, filepath.Join(root, "web", "static", "console.js"))
	page := PageFrom(Blocks{Head: string(head), Body: string(body), JS: string(js)})

	// The legacy page, read directly from the old repository, is the only
	// byte-level truth; local-only reference sha pinned at split time.
	referenceHash := "85C7C6BF0ADFA1776A57CE7254AEC6F21AE3A4D0D3E09CC4FC6FE5FE10FE2E4A"
	digest := sha256.Sum256([]byte(page))
	got := hex.EncodeToString(digest[:])
	if !stringsEqualFold(got, referenceHash) {
		t.Fatalf("assembled page sha256 = %s, want %s", got, referenceHash)
	}
}

func readBlock(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("block read %s: %v", path, err)
	}
	return data
}

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found")
		}
		dir = parent
	}
}

func stringsEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for index := range a {
		ca, cb := a[index], b[index]
		if ca >= 'a' && ca <= 'z' {
			ca -= 'a' - 'A'
		}
		if cb >= 'a' && cb <= 'z' {
			cb -= 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}
