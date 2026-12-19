package consoleweb

import (
	"os"
	"path/filepath"
	"testing"
)

// TestBlocksAreComplete checks the seven blocks assemble into a page whose
// structure is intact: one DOCTYPE, one <body> open/close pair, util, api,
// pages and shell scripts before the main script, footer exactly as the
// legacy file ends.
func TestBlocksAreComplete(t *testing.T) {
	root := repoRoot(t)
	blocks := Blocks{
		Head:  string(readBlock(t, filepath.Join(root, "web", "templates", "head.html"))),
		Body:  string(readBlock(t, filepath.Join(root, "web", "templates", "body.html"))),
		Util:  string(readBlock(t, filepath.Join(root, "web", "static", "util.js"))),
		API:   string(readBlock(t, filepath.Join(root, "web", "static", "api.js"))),
		Pages: string(readBlock(t, filepath.Join(root, "web", "static", "pages.js"))),
		Shell: string(readBlock(t, filepath.Join(root, "web", "static", "shell.js"))),
		JS:    string(readBlock(t, filepath.Join(root, "web", "static", "console.js"))),
	}
	page := PageFrom(blocks)

	if countOf(page, "<!DOCTYPE html>") != 1 {
		t.Fatal("page must carry exactly one DOCTYPE")
	}
	if countOf(page, "<body>") != 1 || countOf(page, "</body>") != 1 {
		t.Fatal("page must carry exactly one body pair")
	}
	if countOf(page, "<script>") != 5 || countOf(page, "</script>") != 5 {
		t.Fatalf("page must carry exactly five script pairs (util + api + pages + shell + main), got %d/%d",
			countOf(page, "<script>"), countOf(page, "</script>"))
	}
	wantSuffix := "</script>\r\n</body>\r\n</html>\r\n"
	if !stringsEqualFold(lastN(page, len(wantSuffix)), wantSuffix) {
		t.Fatalf("page footer wrong: %.60q", lastN(page, 60))
	}
	// Order check: util < api < pages < shell < main.
	utilOpen := indexOf(page, "<script>\r\n"+blocks.Util)
	apiOpen := indexOf(page, "<script>\r\n"+blocks.API)
	pagesOpen := indexOf(page, "<script>\r\n"+blocks.Pages)
	shellOpen := indexOf(page, "<script>\r\n"+blocks.Shell)
	mainOpen := indexOf(page, "<script>\r\n"+blocks.JS)
	if utilOpen < 0 || apiOpen < 0 || pagesOpen < 0 || shellOpen < 0 || mainOpen < 0 {
		t.Fatalf("script blocks not found: util=%d api=%d pages=%d shell=%d main=%d",
			utilOpen, apiOpen, pagesOpen, shellOpen, mainOpen)
	}
	if !(utilOpen < apiOpen && apiOpen < pagesOpen && pagesOpen < shellOpen && shellOpen < mainOpen) {
		t.Fatalf("script order must be util < api < pages < shell < main: got util=%d api=%d pages=%d shell=%d main=%d",
			utilOpen, apiOpen, pagesOpen, shellOpen, mainOpen)
	}
}

// TestModuleSplitPreservesLegacyFunctions checks the extracted functions
// live in their module files and no longer double-define in console.js —
// the module boundaries the functional slices created.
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
	pages := string(readBlock(t, filepath.Join(root, "web", "static", "pages.js")))
	pagesNames := []string{
		"renderTavily", "renderLogRows", "renderLogs", "renderMetrics",
		"renderActivity", "renderUsage", "renderEgress", "renderMemoryPaths",
		"renderFallbackHint", "renderMemoryWriter", "renderSettings",
		"renderInjection", "renderExternalModelEdit", "renderExternalPick",
		"renderExternal", "renderAgents", "renderModelPicker", "renderLogin",
	}
	for _, name := range pagesNames {
		if !stringsContains(pages, "function "+name+"(") {
			t.Errorf("pages.js missing %s", name)
		}
	}
	shell := string(readBlock(t, filepath.Join(root, "web", "static", "shell.js")))
	shellNames := []string{"scopeTag", "healthDot", "navButton", "renderSidebar", "switchPlatform"}
	for _, name := range shellNames {
		if !stringsContains(shell, "function "+name+"(") {
			t.Errorf("shell.js missing %s", name)
		}
	}
	if !stringsContains(shell, "const SETTING_SCOPE = {") {
		t.Error("shell.js missing the SETTING_SCOPE constant block")
	}
	js := string(readBlock(t, filepath.Join(root, "web", "static", "console.js")))
	for _, name := range append(append(append(append([]string{},
		"esc", "fmtNum", "fmtSeconds", "fmtSpeed", "fmtCredit", "maskKey", "signature"),
		apiNames...), pagesNames...), shellNames...) {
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
