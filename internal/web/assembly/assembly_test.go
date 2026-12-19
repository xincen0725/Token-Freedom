package consoleweb

import (
	"os"
	"path/filepath"
	"testing"
)

// TestBlocksAreComplete checks the five blocks assemble into a page whose
// structure is intact: one DOCTYPE, one <body> open/close pair, util and
// api scripts before the main script, footer exactly as the legacy file
// ends.
func TestBlocksAreComplete(t *testing.T) {
	root := repoRoot(t)
	blocks := Blocks{
		Head: string(readBlock(t, filepath.Join(root, "web", "templates", "head.html"))),
		Body: string(readBlock(t, filepath.Join(root, "web", "templates", "body.html"))),
		Util: string(readBlock(t, filepath.Join(root, "web", "static", "util.js"))),
		API:  string(readBlock(t, filepath.Join(root, "web", "static", "api.js"))),
		JS:   string(readBlock(t, filepath.Join(root, "web", "static", "console.js"))),
	}
	page := PageFrom(blocks)

	if countOf(page, "<!DOCTYPE html>") != 1 {
		t.Fatal("page must carry exactly one DOCTYPE")
	}
	if countOf(page, "<body>") != 1 || countOf(page, "</body>") != 1 {
		t.Fatal("page must carry exactly one body pair")
	}
	if countOf(page, "<script>") != 3 || countOf(page, "</script>") != 3 {
		t.Fatalf("page must carry exactly three script pairs (util + api + main), got %d/%d",
			countOf(page, "<script>"), countOf(page, "</script>"))
	}
	wantSuffix := "</script>\r\n</body>\r\n</html>\r\n"
	if !stringsEqualFold(lastN(page, len(wantSuffix)), wantSuffix) {
		t.Fatalf("page footer wrong: %.60q", lastN(page, 60))
	}
	// David vs Goliath order check: util and api scripts must open before
	// the main script, util before api.
	utilOpen := indexOf(page, "<script>\r\n"+blocks.Util)
	apiOpen := indexOf(page, "<script>\r\n"+blocks.API)
	mainOpen := indexOf(page, "<script>\r\n"+blocks.JS)
	if utilOpen < 0 || apiOpen < 0 || mainOpen < 0 {
		t.Fatalf("script blocks not found: util=%d api=%d main=%d", utilOpen, apiOpen, mainOpen)
	}
	if utilOpen >= apiOpen || apiOpen >= mainOpen {
		t.Fatalf("script order must be util < api < main: got util=%d api=%d main=%d", utilOpen, apiOpen, mainOpen)
	}
}

// TestModuleSplitPreservesLegacyFunctions checks the extracted functions
// live in their module files and no longer double-define in console.js —
// the module boundaries the second and third functional slices created.
func TestModuleSplitPreservesLegacyFunctions(t *testing.T) {
	root := repoRoot(t)
	util := string(readBlock(t, filepath.Join(root, "web", "static", "util.js")))
	for _, name := range []string{"esc", "fmtNum", "fmtSeconds", "fmtSpeed", "fmtCredit", "maskKey", "signature"} {
		if !stringsContains(util, "function "+name+"(") {
			t.Errorf("util.js missing %s", name)
		}
	}
	api := string(readBlock(t, filepath.Join(root, "web", "static", "api.js")))
	apiNames := []string{
		"loadMetrics", "loadEgress", "loadTavily", "loadLogs",
		"loadRequests", "loadActivity", "loadUsage", "ensureUsageAccounts",
		"loadSettings", "loadMemoryState", "loadInjection", "loadAgents",
		"loadExternal",
	}
	for _, name := range apiNames {
		if !stringsContains(api, "function "+name+"(") {
			t.Errorf("api.js missing %s", name)
		}
	}
	js := string(readBlock(t, filepath.Join(root, "web", "static", "console.js")))
	for _, name := range append([]string{"esc", "fmtNum", "fmtSeconds", "fmtSpeed", "fmtCredit", "maskKey", "signature"}, apiNames...) {
		if stringsContains(js, "function "+name+"(") {
			t.Errorf("console.js still defines %s — must live in its module once extracted", name)
		}
	}
	if js == "" {
		t.Fatal("console.js is empty after extraction")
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
