package toolarchive

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func bigText(prefix string, size int) string {
	body := strings.Repeat("x", size)
	return "Stdout: " + prefix + "\n" + body + "\nExit Code: 0"
}

func toolRow(content string) map[string]any {
	return map[string]any{"role": "tool", "content": content, "tool_call_id": "c"}
}

func TestArchivedBytesAreReadableAndReceiptNamesPath(t *testing.T) {
	dir := t.TempDir()
	content := bigText("first", 5000)
	history := []map[string]any{toolRow(content), toolRow("recent")}
	moved := ArchiveOldToolResults(history, dir, 1000, 1)
	if moved != 1 {
		t.Fatalf("moved = %d, want 1", moved)
	}
	receipt, _ := history[0]["content"].(string)
	if !strings.Contains(receipt, "[archived]") || !strings.Contains(receipt, "5,0") && !strings.Contains(receipt, " chars moved to ") {
		t.Fatalf("receipt = %q", receipt)
	}
	if !strings.Contains(receipt, "preview: Stdout: first") {
		t.Fatalf("receipt preview = %q", receipt)
	}
	if !strings.Contains(receipt, "do not re-read it or the same range again") {
		t.Fatalf("receipt wording = %q", receipt)
	}
	match := ArchivePathFor(dir, content, "", ".txt")
	if !strings.Contains(receipt, match) {
		t.Fatalf("receipt missing path %q: %q", match, receipt)
	}
	raw, err := os.ReadFile(match)
	if err != nil {
		t.Fatalf("archive not readable: %v", err)
	}
	if string(raw) != content {
		t.Fatal("archived bytes differ from original")
	}
	if history[1]["content"] != "recent" {
		t.Fatal("kept recent row changed")
	}
}

func TestNewestResultsErrorsTinyAndBelowThresholdAreKept(t *testing.T) {
	dir := t.TempDir()
	// keep_recent=2: the newest two big rows stay; older big row moves.
	history := []map[string]any{toolRow(bigText("old", 3000)), toolRow(bigText("mid", 3000)), toolRow(bigText("new", 3000))}
	if moved := ArchiveOldToolResults(history, dir, 1000, 2); moved != 1 {
		t.Fatalf("moved = %d, want 1", moved)
	}
	if strings.Contains(history[1]["content"].(string), "[archived]") || strings.Contains(history[2]["content"].(string), "[archived]") {
		t.Fatal("newest results were archived")
	}

	// Below the threshold nothing happens.
	below := []map[string]any{toolRow(bigText("a", 3000)), toolRow(bigText("b", 3000))}
	if moved := ArchiveOldToolResults(below, dir, 100000, 1); moved != 0 {
		t.Fatalf("below threshold moved = %d", moved)
	}

	// Error results are never moved even when old and large.
	errorText := bigText("fail", 3000) + "\nStderr: boom\nExit Code: 1"
	errorsHistory := []map[string]any{toolRow(errorText), toolRow(bigText("new", 3000))}
	if moved := ArchiveOldToolResults(errorsHistory, dir, 1000, 1); moved != 0 {
		t.Fatalf("error result archived: %d", moved)
	}
	if errorsHistory[0]["content"] != errorText {
		t.Fatal("error content changed")
	}

	// A result under MIN_ARCHIVE_CHARS is not worth a receipt.
	tiny := "Stdout: " + strings.Repeat("y", 500) + "\nExit Code: 0"
	tinyHistory := []map[string]any{toolRow(tiny), toolRow(bigText("new", 3000))}
	if moved := ArchiveOldToolResults(tinyHistory, dir, 100, 1); moved != 0 {
		t.Fatalf("tiny result archived: %d", moved)
	}
}

func TestSamePayloadStoredOnceAndPathIsContentAddressed(t *testing.T) {
	dir := t.TempDir()
	content := bigText("same", 3000)
	first := ArchivePathFor(dir, content, "2026-12-31", ".txt")
	second := ArchivePathFor(dir, bigText("other", 3000), "2026-12-31", ".txt")
	if first == second {
		t.Fatal("different payloads share a path")
	}
	if !strings.HasPrefix(filepath.Base(first), "") || !strings.HasSuffix(first, ".txt") {
		t.Fatalf("path shape = %q", first)
	}
	if got := ArchivePathFor(dir, content, "2026-12-31", ".txt"); got != first {
		t.Fatal("same payload maps to a different path")
	}
	history := []map[string]any{toolRow(content), toolRow(content), toolRow("recent")}
	if moved := ArchiveOldToolResults(history, dir, 1000, 1); moved != 2 {
		t.Fatalf("moved = %d, want 2", moved)
	}
	entries, err := os.ReadDir(filepath.Join(dir, time.Now().Format("2006-01-02")))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("archive files = %d, want 1 (content addressed)", len(entries))
	}
}

func TestReadsArchiveFileIsNotArchivedAgain(t *testing.T) {
	dir := t.TempDir()
	readResult := "Stdout: <path>" + dir + "/2026-12-31/abc.txt</path>\n" + strings.Repeat("z", 3000) + "\nExit Code: 0"
	if !ReadsArchiveFile(readResult, dir) {
		t.Fatal("archive read not recognised")
	}
	history := []map[string]any{toolRow(readResult), toolRow(bigText("new", 3000))}
	if moved := ArchiveOldToolResults(history, dir, 1000, 1); moved != 0 {
		t.Fatalf("archive read archived again: %d", moved)
	}
	if history[0]["content"] != readResult {
		t.Fatal("archive read content changed")
	}
	plain := bigText("plain", 3000)
	if ReadsArchiveFile(plain, dir) {
		t.Fatal("plain result misdetected as archive read")
	}
}

func TestPruneRemovesOnlyOldDayDirs(t *testing.T) {
	dir := t.TempDir()
	oldDay := filepath.Join(dir, "2020-01-01")
	newDay := filepath.Join(dir, time.Now().Format("2006-01-02"))
	for _, day := range []string{oldDay, newDay} {
		if err := os.MkdirAll(day, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(day, "x.txt"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(oldDay, past, past); err != nil {
		t.Fatal(err)
	}
	Prune(dir, 7)
	if _, err := os.Stat(oldDay); !os.IsNotExist(err) {
		t.Fatal("old day directory not pruned")
	}
	if _, err := os.Stat(newDay); err != nil {
		t.Fatal("current day directory pruned")
	}
}
