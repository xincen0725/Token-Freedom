package consoleweb

import (
	"os"
	"path/filepath"
	"testing"
)

// TestBlocksAreComplete checks the four blocks assemble into a page whose
// structure is intact: one DOCTYPE, one <body> open/close pair, util script
// before the main script, footer exactly as the legacy file ends.
func TestBlocksAreComplete(t *testing.T) {
	root := repoRoot(t)
	blocks := Blocks{
		Head: string(readBlock(t, filepath.Join(root, "web", "templates", "head.html"))),
		Body: string(readBlock(t, filepath.Join(root, "web", "templates", "body.html"))),
		Util: string(readBlock(t, filepath.Join(root, "web", "static", "util.js"))),
		JS:   string(readBlock(t, filepath.Join(root, "web", "static", "console.js"))),
	}
	page := PageFrom(blocks)

	if countOf(page, "<!DOCTYPE html>") != 1 {
		t.Fatal("page must carry exactly one DOCTYPE")
	}
	if countOf(page, "<body>") != 1 || countOf(page, "</body>") != 1 {
		t.Fatal("page must carry exactly one body pair")
	}
	if countOf(page, "<script>") != 2 || countOf(page, "</script>") != 2 {
		t.Fatalf("page must carry exactly two script pairs (util + main), got %d/%d",
			countOf(page, "<script>"), countOf(page, "</script>"))
	}
	wantSuffix := "</script>\r\n</body>\r\n</html>\r\n"
	if !stringsEqualFold(lastN(page, len(wantSuffix)), wantSuffix) {
		t.Fatalf("page footer wrong: %.60q", lastN(page, 60))
	}
	// David vs Goliath order check: util script must open before the main.
	utilOpen := indexOf(page, "<script>\r\n"+blocks.Util)
	mainOpen := indexOf(page, "<script>\r\n"+blocks.JS)
	if utilOpen < 0 || mainOpen < 0 || utilOpen >= mainOpen {
		t.Fatalf("util script must precede main script: util=%d main=%d", utilOpen, mainOpen)
	}
}

// TestModuleSplitPreservesLegacyFunctions checks the seven extracted
// functions live in util.js and no longer double-define in console.js —
// the module boundary the second functional slice created.
func TestModuleSplitPreservesLegacyFunctions(t *testing.T) {
	root := repoRoot(t)
	util := string(readBlock(t, filepath.Join(root, "web", "static", "util.js")))
	for _, name := range []string{"esc", "fmtNum", "fmtSeconds", "fmtSpeed", "fmtCredit", "maskKey", "signature"} {
		if !stringsContains(util, "function "+name+"(") {
			t.Errorf("util.js missing %s", name)
		}
	}
	js := string(readBlock(t, filepath.Join(root, "web", "static", "console.js")))
	for _, name := range []string{"esc", "fmtNum", "fmtSeconds", "fmtSpeed", "fmtCredit", "maskKey", "signature"} {
		if stringsContains(js, "function "+name+"(") {
			t.Errorf("console.js still defines %s — must live in util.js once extracted", name)
		}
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

func countOf(text, part string) int {
	count := 0
	from := 0
	for {
		at := indexOfFrom(text, part, from)
		if at < 0 {
			return count
		}
		count++
		from = at + len(part)
	}
}

func indexOf(text, part string) int { return indexOfFrom(text, part, 0) }

func indexOfFrom(text, part string, from int) int {
	if from < 0 {
		from = 0
	}
	for i := from; i+len(part) <= len(text); i++ {
		if text[i:i+len(part)] == part {
			return i
		}
	}
	return -1
}

func stringsContains(text, part string) bool {
	return len(part) == 0 || (len(text) >= len(part) && indexOf(text, part) >= 0)
}

func lastN(text string, n int) string {
	if n >= len(text) {
		return text
	}
	return text[len(text)-n:]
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
