// Package tooloutput ports legacy providers/tool_output.py: semantic
// compression of tool results before they re-enter the transcript.
//
// A tool result routinely arrives at machine size: ls -la on thousands of
// files, grep with hundreds of hits, git status over a monorepo. Forwarded
// verbatim it crowds out the dialogue. Three safety rules are kept verbatim:
//
//  1. An error result is never compressed.
//  2. A filter that returns nothing, or something longer, loses.
//  3. Very small and very large inputs are skipped (MIN/MAX_COMPRESS_CHARS).
//
// Pure text in, text out: no I/O, no settings, no state.
package tooloutput

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MinCompressChars: below this, compression cannot pay for the loss of fidelity.
const MinCompressChars = 800

// MaxCompressChars: above this, the text is left to the budget compressor.
const MaxCompressChars = 200000

// DetectWindow: detection only looks at the head of the result.
const DetectWindow = 4000

// GrepPerFile is how many hits one file may show in a compacted grep.
const GrepPerFile = 8

// NoiseDirs are directories that are noise in a listing aimed at a model.
var NoiseDirs = map[string]bool{
	".git": true, "node_modules": true, "__pycache__": true, ".venv": true,
	"venv": true, ".mypy_cache": true, ".pytest_cache": true, ".ruff_cache": true,
}

// ExtSummaryTop is how many extension buckets the summary line names before
// saying "+N more".
const ExtSummaryTop = 4

var (
	reGitLog      = regexp.MustCompile(`(?m)^[*|/\\ ]*commit [0-9a-f]{7,40}$`)
	reGitDiff     = regexp.MustCompile(`(?m)^diff --git `)
	reGitDiffHunk = regexp.MustCompile(`(?m)^@@ `)
	reGitStatus   = regexp.MustCompile(`(?m)^On branch |^nothing to commit|^Changes (not |to be )|^Untracked files:`)
	rePorcelain   = regexp.MustCompile(`(?m)^[ MADRCU?!][ MADRCU?!] \S`)
	reBuild       = regexp.MustCompile(`(?im)^(npm (warn|error|ERR!)|yarn (warn|error)|\s*Compiling\s+\S+|\s*Downloading\s+\S+|added \d+ package|\[ERROR\]|BUILD (SUCCESS|FAILED)|\s*Finished\s+|Successfully (installed|built)|ERROR:)`)
	reTreeGlyph   = regexp.MustCompile(`[├└]──|│  `)
	reLsRow       = regexp.MustCompile(`(?m)^[-dlbcps][rwx-]{9}`)
	reLsTotal     = regexp.MustCompile(`(?m)^total \d+$`)
	reLsDate      = regexp.MustCompile(`\s+(Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)\s+\d{1,2}\s+(\d{4}|\d{2}:\d{2})\s+`)
	reStdout      = regexp.MustCompile(`(?m)^Stdout:[ \t]?`)
	reReceiptTail = regexp.MustCompile(`(?m)^(?:Stderr|Exit Code|Signal|Duration|Wall time)\b.*$`)
)

func runeLen(text string) int { return utf8.RuneCountInString(text) }

// humanSize mirrors Python f"{size/1048576:.1f}M" / f"{size/1024:.1f}K".
func humanSize(size int) string {
	if size >= 1048576 {
		return strconv.FormatFloat(float64(size)/1048576.0, 'f', 1, 64) + "M"
	}
	if size >= 1024 {
		return strconv.FormatFloat(float64(size)/1024.0, 'f', 1, 64) + "K"
	}
	return strconv.Itoa(size) + "B"
}

func isDigitRune(r rune) bool { return unicode.IsDigit(r) }

func allDigits(text string) bool {
	if text == "" {
		return false
	}
	for _, r := range text {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// parseLsRow returns (file type first char, size, name) from one ls -l row.
func parseLsRow(line string) (byte, int, string, bool) {
	loc := reLsDate.FindStringIndex(line)
	if loc == nil {
		return 0, 0, "", false
	}
	name := line[loc[1]:]
	before := strings.Fields(line[:loc[0]])
	if len(before) < 4 {
		return 0, 0, "", false
	}
	perms := before[0]
	if perms == "" {
		return 0, 0, "", false
	}
	size := 0
	for index := len(before) - 1; index >= 0; index-- {
		token := before[index]
		if allDigits(token) {
			if parsed, err := strconv.Atoi(token); err == nil {
				size = parsed
			}
			break
		}
	}
	return perms[0], size, name, true
}

// CompactLs turns ls -l output into dirs, files with sizes, then a summary.
func CompactLs(text string) string {
	dirs := []string{}
	type fileRow struct{ name, size string }
	files := []fileRow{}
	byExt := map[string]int{}
	extOrder := []string{}
	countExt := func(ext string) {
		if _, seen := byExt[ext]; !seen {
			extOrder = append(extOrder, ext)
		}
		byExt[ext]++
	}
	for _, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "total ") {
			continue
		}
		kind, size, name, ok := parseLsRow(line)
		if !ok {
			continue
		}
		if name == "." || name == ".." || NoiseDirs[name] {
			continue
		}
		if kind == 'd' {
			dirs = append(dirs, name)
		} else if kind == '-' || kind == 'l' {
			dot := strings.LastIndex(name, ".")
			ext := "no ext"
			if dot > 0 {
				ext = name[dot:]
			}
			countExt(ext)
			files = append(files, fileRow{name: name, size: humanSize(size)})
		}
	}
	if len(dirs) == 0 && len(files) == 0 {
		return text
	}
	out := make([]string, 0, len(dirs)+len(files)+2)
	for _, name := range dirs {
		out = append(out, name+"/")
	}
	for _, file := range files {
		out = append(out, file.name+"  "+file.size)
	}
	summary := "\nSummary: " + strconv.Itoa(len(files)) + " files, " + strconv.Itoa(len(dirs)) + " dirs"
	if len(byExt) > 0 {
		ordered := append([]string{}, extOrder...)
		sort.SliceStable(ordered, func(i, j int) bool { return byExt[ordered[i]] > byExt[ordered[j]] })
		top := ordered
		if len(top) > ExtSummaryTop {
			top = top[:ExtSummaryTop]
		}
		parts := make([]string, 0, len(top))
		for _, ext := range top {
			parts = append(parts, strconv.Itoa(byExt[ext])+" "+ext)
		}
		summary += " (" + strings.Join(parts, ", ")
		if len(byExt) > ExtSummaryTop {
			summary += ", +" + strconv.Itoa(len(byExt)-ExtSummaryTop) + " more"
		}
		summary += ")"
	}
	out = append(out, summary)
	return strings.Join(out, "\n")
}

// CompactGrep groups file:line:content rows per file, capped per file.
func CompactGrep(text string) string {
	type hit struct{ lineno, content string }
	byFile := map[string][]hit{}
	filesOrder := []string{}
	total := 0
	for _, line := range strings.Split(text, "\n") {
		first := strings.Index(line, ":")
		if first < 0 {
			continue
		}
		secondRel := strings.Index(line[first+1:], ":")
		if secondRel < 0 {
			continue
		}
		second := first + 1 + secondRel
		file := line[:first]
		lineno := line[first+1 : second]
		if !allDigits(lineno) {
			continue
		}
		total++
		if _, seen := byFile[file]; !seen {
			filesOrder = append(filesOrder, file)
		}
		byFile[file] = append(byFile[file], hit{lineno: lineno, content: line[second+1:]})
	}
	if total == 0 {
		return text
	}
	out := []string{strconv.Itoa(total) + " matches in " + strconv.Itoa(len(byFile)) + "F:", ""}
	sort.Strings(filesOrder)
	for _, file := range filesOrder {
		hits := byFile[file]
		out = append(out, "[file] "+file+" ("+strconv.Itoa(len(hits))+"):")
		limit := len(hits)
		if limit > GrepPerFile {
			limit = GrepPerFile
		}
		for _, item := range hits[:limit] {
			lineNo := item.lineno
			if runeLen(lineNo) < 4 {
				lineNo = strings.Repeat(" ", 4-runeLen(lineNo)) + lineNo
			}
			out = append(out, "  "+lineNo+": "+strings.TrimSpace(item.content))
		}
		if len(hits) > GrepPerFile {
			out = append(out, "  +"+strconv.Itoa(len(hits)-GrepPerFile))
		}
		out = append(out, "")
	}
	return strings.Join(out, "\n")
}

// CompactPaths turns a long list of bare paths into count plus head and tail.
func CompactPaths(text string) string {
	lines := []string{}
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) < 40 {
		return text
	}
	head := lines[:15]
	tail := lines[len(lines)-5:]
	omitted := len(lines) - len(head) - len(tail)
	out := append([]string{}, head...)
	out = append(out, "... (+"+strconv.Itoa(omitted)+" more paths, "+strconv.Itoa(len(lines))+" total)")
	out = append(out, tail...)
	return strings.Join(out, "\n")
}

func isGrepLine(line string) bool {
	first := strings.Index(line, ":")
	if first < 0 {
		return false
	}
	secondRel := strings.Index(line[first+1:], ":")
	if secondRel < 0 {
		return false
	}
	second := first + 1 + secondRel
	return allDigits(line[first+1 : second])
}

func isPathLike(line string) bool {
	stripped := strings.TrimSpace(line)
	if stripped == "" {
		return false
	}
	if len(stripped) >= 3 && unicode.IsLetter(rune(stripped[0])) && stripped[1] == ':' && (stripped[2] == '\\' || stripped[2] == '/') {
		return true
	}
	if strings.Contains(stripped, ":") {
		return false
	}
	return strings.HasPrefix(stripped, ".") || strings.HasPrefix(stripped, "/") || strings.Contains(stripped, "/")
}

func mostlyPorcelain(head string) bool {
	lines := []string{}
	for _, line := range strings.Split(head, "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) < 3 {
		return false
	}
	matched := 0
	for _, line := range lines {
		if rePorcelain.MatchString(line) {
			matched++
		}
	}
	return float64(matched)/float64(len(lines)) >= 0.6
}

func headRunes(text string, count int) string {
	runes := []rune(text)
	if len(runes) <= count {
		return text
	}
	return string(runes[:count])
}

// detect returns the filter that fits this text's shape, or nil. Order is
// load-bearing: build output before porcelain (overlapping shapes) and git
// status before the generic path list.
func detect(text string) func(string) string {
	head := headRunes(text, DetectWindow)
	if reGitLog.MatchString(head) {
		return nil
	}
	if reGitDiff.MatchString(head) || reGitDiffHunk.MatchString(head) {
		return nil
	}
	if reBuild.MatchString(head) {
		return nil
	}
	if reGitStatus.MatchString(head) || mostlyPorcelain(head) {
		return nil
	}
	nonEmpty := []string{}
	for _, line := range strings.Split(head, "\n") {
		if strings.TrimSpace(line) != "" {
			nonEmpty = append(nonEmpty, line)
		}
	}
	firstFive := nonEmpty
	if len(firstFive) > 5 {
		firstFive = firstFive[:5]
	}
	for _, line := range firstFive {
		if isGrepLine(line) {
			return CompactGrep
		}
	}
	if len(nonEmpty) >= 40 {
		allPaths := true
		for _, line := range nonEmpty {
			if !isPathLike(line) {
				allPaths = false
				break
			}
		}
		if allPaths {
			return CompactPaths
		}
	}
	if reTreeGlyph.MatchString(head) {
		return nil
	}
	if reLsTotal.MatchString(head) || len(reLsRow.FindAllStringIndex(head, -1)) >= 3 {
		return CompactLs
	}
	return nil
}

// LooksLikeError reports whether a tool result text carries a failure receipt.
func LooksLikeError(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		if after, ok := strings.CutPrefix(line, "Exit Code: "); ok {
			if isPositiveDecimal(after) {
				return true
			}
			// ^Exit Code: (?!\d): a non-digit (or end of line) after the prefix.
			if after == "" || !isDigitRune(firstRune(after)) {
				return true
			}
			continue
		}
		if after, ok := strings.CutPrefix(line, "Stderr: "); ok {
			if !strings.HasPrefix(after, "(empty)") && strings.TrimSpace(after) != "" {
				return true
			}
			continue
		}
		if strings.HasPrefix(line, "Traceback (most recent call last):") {
			return true
		}
		for _, prefix := range []string{"Error: ", "ERROR: ", "FATAL: ", "Exception: "} {
			if after, ok := strings.CutPrefix(line, prefix); ok {
				if after != "" && !unicode.IsSpace(firstRune(after)) {
					return true
				}
			}
		}
	}
	return false
}

func firstRune(text string) rune {
	r, _ := utf8.DecodeRuneInString(text)
	return r
}

func isPositiveDecimal(text string) bool {
	if text == "" || text[0] < '1' || text[0] > '9' {
		return false
	}
	for index := 1; index < len(text); index++ {
		if text[index] < '0' || text[index] > '9' {
			return false
		}
	}
	return true
}

// splitReceipt splits the executor's receipt wrapper into (head, body, tail).
func splitReceipt(text string) (string, string, string) {
	loc := reStdout.FindStringIndex(text)
	if loc == nil {
		return "", text, ""
	}
	head := text[:loc[1]]
	rest := text[loc[1]:]
	tailLoc := reReceiptTail.FindStringIndex(rest)
	if tailLoc == nil {
		return head, rest, ""
	}
	return head, rest[:tailLoc[0]], rest[tailLoc[0]:]
}

// splitGuardNote separates a trailing [gateway loop guard] note from the
// payload; the note is carried through verbatim and never compacted.
func splitGuardNote(text string) (string, string) {
	const marker = "\n\n[gateway loop guard]"
	index := strings.LastIndex(text, marker)
	if index < 0 {
		return text, ""
	}
	return text[:index], text[index:]
}

// Compress compresses one tool result, or returns it untouched. isError lets
// a caller that knows the result failed suppress compression explicitly; the
// text-based receipt check runs either way.
func Compress(text string, isError bool) string {
	if isError || LooksLikeError(text) {
		return text
	}
	payload, note := splitGuardNote(text)
	if note != "" {
		compacted := Compress(payload, isError)
		if compacted == payload {
			return text
		}
		return compacted + note
	}
	size := runeLen(text)
	if size < MinCompressChars || size > MaxCompressChars {
		return text
	}
	head, body, tail := splitReceipt(text)
	chooser := detect(body)
	if chooser == nil {
		return text
	}
	out := chooser(body)
	if out == "" || runeLen(out) >= runeLen(body) {
		return text
	}
	rebuilt := head + out
	if tail != "" && !strings.HasSuffix(out, "\n") {
		rebuilt += "\n"
	}
	rebuilt += tail
	if runeLen(rebuilt) >= size {
		return text
	}
	return rebuilt
}
