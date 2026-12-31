package tooloutput

import (
	"fmt"
	"strings"
	"testing"
)

func lsText(count int, size int) string {
	rows := []string{fmt.Sprintf("total %d", count*size)}
	rows = append(rows,
		"drwxr-xr-x  2 u u  4096 Jan  5 10:00 src",
		"drwxr-xr-x  9 u u  4096 Jan  5 10:00 .git",
	)
	for index := 0; index < count; index++ {
		rows = append(rows, fmt.Sprintf("-rw-r--r--  1 u u  %d Jan  5 10:00 file%02d.py", size, index))
	}
	return strings.Join(rows, "\n")
}

func grepText(files, hits int) string {
	rows := []string{}
	for index := 0; index < files*hits; index++ {
		rows = append(rows, fmt.Sprintf("src/mod%02d.py:%d:    result = call_%d()", index%files, index+1, index))
	}
	return strings.Join(rows, "\n")
}

func pathsText(count int) string {
	rows := []string{}
	for index := 0; index < count; index++ {
		rows = append(rows, fmt.Sprintf("src/pkg/mod_%03d.py", index))
	}
	return strings.Join(rows, "\n")
}

func wrapped(count int) string {
	return "Stdout: " + lsText(count, 4096) + "\nStderr: (empty)\nExit Code: 0\nSignal: (none)"
}

func TestErrorResultKeepsItsTrace(t *testing.T) {
	text := lsText(60, 4096) + "\nStderr: ls: cannot access 'nope': No such file\nExit Code: 2"
	if got := Compress(text, false); got != text {
		t.Fatalf("error result was compressed: %q", got)
	}
	failed := lsText(60, 4096) + "\nStderr: (empty)\nExit Code: 1"
	if got := Compress(failed, false); got != failed {
		t.Fatal("non-zero exit code alone must block compression")
	}
}

func TestSuccessReceiptDoesNotBlockCompression(t *testing.T) {
	text := lsText(60, 4096) + "\nStderr: (empty)\nExit Code: 0"
	out := Compress(text, false)
	if out == text || !strings.Contains(out, "Summary:") {
		t.Fatalf("successful listing not compressed: %q", out)
	}
}

func TestReceiptWrapperSurvivesCompression(t *testing.T) {
	text := wrapped(60)
	out := Compress(text, false)
	if out == text {
		t.Fatal("wrapped listing was not compressed")
	}
	for _, want := range []string{"Stdout:", "Stderr: (empty)", "Exit Code: 0", "Signal: (none)"} {
		if !strings.Contains(out, want) {
			t.Errorf("wrapper lost %q: %q", want, out)
		}
	}
	if !strings.HasPrefix(out, "Stdout:") {
		t.Fatalf("output does not start with Stdout: %q", out[:20])
	}
	withDuration := wrapped(60) + "\nDuration: 1.2s"
	if out := Compress(withDuration, false); !strings.Contains(out, "Duration: 1.2s") {
		t.Fatalf("unusual receipt tail lost: %q", out)
	}
}

func TestUnwrappedAndExplicitFlag(t *testing.T) {
	text := lsText(60, 4096)
	out := Compress(text, false)
	if out == text || !strings.Contains(out, "Summary:") {
		t.Fatal("unwrapped listing was not compressed")
	}
	if got := Compress(text, true); got != text {
		t.Fatal("explicit is_error flag must win over the text")
	}
	trace := lsText(60, 4096) + "\nTraceback (most recent call last):\n  File \"x.py\""
	if !LooksLikeError(trace) || Compress(trace, false) != trace {
		t.Fatal("traceback must be recognised as an error")
	}
}

func TestVerySmallAndVeryLargeInputsAreSkipped(t *testing.T) {
	small := "-rw-r--r-- 1 u u 9 Jan  5 10:00 a.txt"
	if runeLen(small) >= MinCompressChars || Compress(small, false) != small {
		t.Fatal("small input must be skipped")
	}
	huge := lsText(1, 4096) + "\n" + strings.Repeat("z", MaxCompressChars+1)
	if Compress(huge, false) != huge {
		t.Fatal("huge input must be left to the budget compressor")
	}
}

func TestDetectionOrder(t *testing.T) {
	cargoRows := []string{}
	for index := 0; index < 80; index++ {
		cargoRows = append(cargoRows, fmt.Sprintf("   Compiling crate_%02d v0.1.0 (/work/crate_%02d)", index, index))
	}
	cargo := strings.Join(cargoRows, "\n")
	if detect(cargo) != nil || Compress(cargo, false) != cargo {
		t.Fatal("build output must not be read as git status")
	}
	statusRows := []string{}
	for index := 0; index < 80; index++ {
		statusRows = append(statusRows, fmt.Sprintf(" M src/file%02d.py", index))
	}
	status := strings.Join(statusRows, "\n")
	if detect(status) != nil || Compress(status, false) != status {
		t.Fatal("git status porcelain rows must be kept")
	}
	diff := "diff --git a/x b/x\n" + strings.Repeat("+line 1\n", 200)
	if Compress(diff, false) != diff {
		t.Fatal("diff must be kept")
	}
	logRows := []string{}
	for index := 0; index < 60; index++ {
		logRows = append(logRows, fmt.Sprintf("commit %040x", index))
	}
	log := strings.Join(logRows, "\n")
	if Compress(log, false) != log {
		t.Fatal("git log must be kept")
	}
	tree := strings.Join(append([]string{"src/"}, repeatLines("├── file%d.py", 100)...), "\n")
	if Compress(tree, false) != tree {
		t.Fatal("tree shape must be kept")
	}
}

func repeatLines(pattern string, count int) []string {
	out := make([]string, 0, count)
	for index := 0; index < count; index++ {
		out = append(out, fmt.Sprintf(pattern, index))
	}
	return out
}

func TestCompactLsDropsNoiseAndSummarises(t *testing.T) {
	out := CompactLs(lsText(10, 4096))
	for _, banned := range []string{".git"} {
		if strings.Contains(out, banned) {
			t.Errorf("noise dir kept: %q", out)
		}
	}
	for _, want := range []string{"src/", "file00.py", "Summary: 10 files, 1 dirs", ".py"} {
		if !strings.Contains(out, want) {
			t.Errorf("compact_ls missing %q: %q", want, out)
		}
	}
}

func TestCompactGrepGroupsPerFileAndCaps(t *testing.T) {
	out := CompactGrep(grepText(3, 20))
	if !strings.Contains(out, "60 matches in 3F:") {
		t.Fatalf("header missing: %q", out)
	}
	if got := strings.Count(out, "result = call_"); got != 3*GrepPerFile {
		t.Fatalf("shown hits = %d, want %d", got, 3*GrepPerFile)
	}
	if !strings.Contains(out, fmt.Sprintf("+%d", 20-GrepPerFile)) {
		t.Fatalf("overrun marker missing: %q", out)
	}
}

func TestCompactPathsKeepsHeadAndTail(t *testing.T) {
	out := CompactPaths(pathsText(200))
	for _, want := range []string{"mod_000.py", "mod_199.py", "200 total"} {
		if !strings.Contains(out, want) {
			t.Errorf("compact_paths missing %q", want)
		}
	}
	if lines := len(strings.Split(out, "\n")); lines >= 200 {
		t.Fatalf("lines = %d, want < 200", lines)
	}
	short := strings.Join([]string{"src/a0.py", "src/a1.py"}, "\n")
	if CompactPaths(short) != short {
		t.Fatal("short path list must be untouched")
	}
}

func TestLoopGuardNoteSurvivesGrepCompaction(t *testing.T) {
	note := "\n\n[gateway loop guard] 这个工具调用（grep）及其结果在最近 20 次调用中已出现 3 次" +
		"\n[gateway loop guard] 不要再次调用它"
	text := grepText(3, 20) + note
	out := Compress(text, false)
	if !strings.HasSuffix(out, note) {
		t.Fatalf("loop guard note lost: %q", out)
	}
	if !strings.Contains(out, "[gateway loop guard]") {
		t.Fatal("marker missing")
	}
	if len([]rune(out)) >= len([]rune(text)) {
		t.Fatal("payload was not compacted")
	}
	onlyNote := "short result" + "\n\n[gateway loop guard] 只有提示"
	if Compress(onlyNote, false) != onlyNote {
		t.Fatal("note-only short result must be untouched")
	}
}
