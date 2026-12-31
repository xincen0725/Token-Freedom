// Package toolarchive ports legacy providers/tool_archive.py: move old tool
// results out of the transcript and onto disk, leaving a one-line receipt.
//
// Four rules prevent real loss:
//  1. An error result is never archived.
//  2. The most recent results are never archived.
//  3. Nothing happens below the total threshold.
//  4. A read of an archive file is never archived again.
//
// Archives are content-addressed (sha256 prefix over the day directory), so
// the same payload is stored once and re-archiving is idempotent.
package toolarchive

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/xincen0725/token-freedom/internal/core/tooloutput"
)

// ArchiveThresholdChars: total tool-result chars above which archiving starts.
const ArchiveThresholdChars = 256 * 1024

// ArchiveKeepRecent: newest tool results always kept verbatim.
const ArchiveKeepRecent = 5

// MinArchiveChars: below this a result is not worth a receipt.
const MinArchiveChars = 2000

// ArchiveRetentionDays: days an archive directory survives.
const ArchiveRetentionDays = 7

// ReceiptPreviewChars: how much of the original is quoted in the receipt.
const ReceiptPreviewChars = 160

var reReadPath = regexp.MustCompile(`<path>([^<]+)</path>`)

func runeLen(text string) int { return utf8.RuneCountInString(text) }

func headRunes(text string, count int) string {
	runes := []rune(text)
	if len(runes) <= count {
		return text
	}
	return string(runes[:count])
}

func roleName(row map[string]any) string {
	raw, _ := row["role"].(string)
	return strings.ToLower(strings.TrimSpace(raw))
}

// formatThousands mirrors Python f"{size:,}".
func formatThousands(value int) string {
	digits := strconv.Itoa(value)
	negative := strings.HasPrefix(digits, "-")
	if negative {
		digits = digits[1:]
	}
	var out []byte
	for index, r := range []byte(digits) {
		if index > 0 && (len(digits)-index)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, r)
	}
	if negative {
		return "-" + string(out)
	}
	return string(out)
}

// ArchivePathFor is where one payload lives:
// <archive_dir>/<YYYY-MM-DD>/<sha16><suffix>.
func ArchivePathFor(archiveDir, content, day, suffix string) string {
	if day == "" {
		day = time.Now().Format("2006-01-02")
	}
	if suffix == "" {
		suffix = ".txt"
	}
	sum := sha256.Sum256([]byte(strings.ToValidUTF8(content, "\uFFFD")))
	digest := hex.EncodeToString(sum[:])[:16]
	return filepath.Join(archiveDir, day, digest+suffix)
}

// Receipt is the one-line stand-in that replaces an archived result.
func Receipt(path string, size int, preview string) string {
	firstLine := strings.SplitN(strings.TrimSpace(preview), "\n", 2)[0]
	if runeLen(firstLine) > ReceiptPreviewChars {
		firstLine = headRunes(firstLine, ReceiptPreviewChars)
	}
	return fmt.Sprintf("[archived] %s chars moved to %s\n[archived] preview: %s\n[archived] read that file only if you need lines beyond the preview; do not re-read it or the same range again",
		formatThousands(size), path, firstLine)
}

// ReadsArchiveFile reports whether content is itself a read of a file inside
// the archive (client read header <path>...</path>, or a quoted archive root).
func ReadsArchiveFile(content, archiveDir string) bool {
	head := headRunes(content, 600)
	root := strings.ToLower(strings.TrimRight(strings.ReplaceAll(archiveDir, "\\", "/"), "/"))
	if match := reReadPath.FindStringSubmatch(head); match != nil {
		path := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(match[1]), "\\", "/"))
		if root != "" && strings.HasPrefix(path, root+"/") {
			return true
		}
		base := strings.ToLower(filepath.Base(filepath.FromSlash(archiveDir)))
		if base != "" && strings.Contains(path, "/"+base+"/") {
			return true
		}
	}
	if root == "" {
		return false
	}
	return strings.Contains(strings.ToLower(strings.ReplaceAll(head, "\\", "/")), root)
}

// Prune deletes day-directories older than keepDays. Never fails a caller.
func Prune(archiveDir string, keepDays int) {
	if keepDays == 0 {
		keepDays = ArchiveRetentionDays
	}
	info, err := os.Stat(archiveDir)
	if err != nil || !info.IsDir() {
		return
	}
	entries, err := os.ReadDir(archiveDir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-time.Duration(keepDays) * 24 * time.Hour)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(archiveDir, entry.Name())
		childInfo, err := entry.Info()
		if err != nil {
			continue
		}
		if !childInfo.ModTime().Before(cutoff) {
			continue
		}
		children, err := os.ReadDir(path)
		if err != nil {
			continue
		}
		for _, child := range children {
			_ = os.Remove(filepath.Join(path, child.Name()))
		}
		_ = os.Remove(path)
	}
}

// ArchiveOldToolResults archives older tool rows in place, returning how many
// were moved. Rows are walked newest to oldest so keep-recent, errors and
// archive-reads are decided against the current tail.
func ArchiveOldToolResults(history []map[string]any, archiveDir string, thresholdChars, keepRecent int) int {
	if archiveDir == "" || len(history) == 0 {
		return 0
	}
	if thresholdChars == 0 {
		thresholdChars = ArchiveThresholdChars
	}
	if keepRecent == 0 {
		keepRecent = ArchiveKeepRecent
	}
	positions := []int{}
	for index, row := range history {
		if roleName(row) != "tool" {
			continue
		}
		content, ok := row["content"].(string)
		if ok && content != "" {
			positions = append(positions, index)
		}
	}
	if len(positions) == 0 {
		return 0
	}
	total := 0
	for _, index := range positions {
		content, _ := history[index]["content"].(string)
		total += runeLen(content)
	}
	if total <= thresholdChars {
		return 0
	}

	ordered := make([]int, len(positions))
	for i := range positions {
		ordered[i] = positions[len(positions)-1-i]
	}
	protected := map[int]bool{}
	for i := 0; i < len(ordered) && i < keepRecent; i++ {
		protected[ordered[i]] = true
	}
	moved := 0
	day := time.Now().Format("2006-01-02")
	for _, index := range ordered {
		if total <= thresholdChars {
			break
		}
		if protected[index] {
			continue
		}
		row := history[index]
		content, _ := row["content"].(string)
		if runeLen(content) < MinArchiveChars {
			continue
		}
		if tooloutput.LooksLikeError(content) {
			continue
		}
		if ReadsArchiveFile(content, archiveDir) {
			continue
		}
		path := ArchivePathFor(archiveDir, content, day, ".txt")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			continue
		}
		if _, err := os.Stat(path); os.IsNotExist(err) {
			if err := os.WriteFile(path, []byte(strings.ToValidUTF8(content, "\uFFFD")), 0o644); err != nil {
				continue
			}
		}
		receipt := Receipt(path, runeLen(content), headRunes(content, ReceiptPreviewChars))
		row["content"] = receipt
		total -= runeLen(content) - runeLen(receipt)
		moved++
	}
	if moved > 0 {
		Prune(archiveDir, ArchiveRetentionDays)
	}
	return moved
}
