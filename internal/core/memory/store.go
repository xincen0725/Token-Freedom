package memory

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// ArchiveSuffix names the verbatim copy of an oversized profile.
const ArchiveSuffix = ".archive.md"

// BlockHeader is the heading of the profile envelope body.
const BlockHeader = "## Memory Block"

// RawStart / RawEnd fence the CLI profile's JSON trailer.
const (
	RawStart = "<!-- RAW_JSON_START"
	RawEnd   = "RAW_JSON_END -->"
)

// MarkdownSection is the heading the gateway owns inside a plain-Markdown
// memory file; everything outside it belongs to the client or the operator.
const MarkdownSection = "## 记忆（网关维护）"

// MemoryRoot is the CLI store directory (~/.workbuddy-ai/memory by default,
// APIHUB_MEMORY_ROOT overrides), where <uid>_memory.md profiles live.
func MemoryRoot() string {
	if override := os.Getenv("APIHUB_MEMORY_ROOT"); override != "" {
		return override
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".workbuddy-ai", "memory")
	}
	return filepath.Join(home, ".workbuddy-ai", "memory")
}

// GatewayRoot is the gateway's install root where the fallback memory/
// directory is created. APIHUB_GATEWAY_ROOT overrides; otherwise the running
// executable's directory (legacy resolved it from the source file's location).
func GatewayRoot() string {
	if override := os.Getenv("APIHUB_GATEWAY_ROOT"); override != "" {
		return override
	}
	if exe, err := os.Executable(); err == nil {
		return filepath.Dir(exe)
	}
	if cwd, err := os.Getwd(); err == nil {
		return cwd
	}
	return "."
}

// EnsureFallbackDir creates the gateway-owned fallback directory if missing
// and returns its path; ok is false when it could not be created.
func EnsureFallbackDir() (string, bool) {
	root := filepath.Join(GatewayRoot(), GatewayMemoryDir)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", false
	}
	return root, true
}

// Absolute resolves the display paths against a real filesystem root: "~"
// expands to the client home, a relative path joins base (the configured
// project root, else the process cwd), an absolute path is used as-is.
func (p Paths) Absolute(base string) map[string]string {
	root := base
	if root == "" {
		root, _ = os.Getwd()
	}
	return map[string]string{
		"system":  resolveOne(p.System, root),
		"today":   resolveOne(p.Today, root),
		"project": resolveOne(p.Project, root),
	}
}

func resolveOne(value, root string) string {
	native := filepath.FromSlash(value)
	if filepath.IsAbs(native) {
		return filepath.Clean(native)
	}
	if strings.HasPrefix(value, "~") {
		// Legacy _resolve_one expands "~" with pathlib's expanduser, which
		// reads the OS home and ignores APIHUB_CLIENT_HOME (that override
		// only steers the client-config lookup in find_memory_target).
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			home = ClientHome()
		}
		rest := strings.TrimPrefix(value, "~")
		rest = strings.TrimLeft(rest, "/\\")
		if rest == "" {
			return home
		}
		return filepath.Join(home, filepath.FromSlash(rest))
	}
	return filepath.Join(root, native)
}

// Target is a concrete memory file on this disk, and how to write it.
type Target struct {
	Path     string
	Storage  string
	Platform string
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func newestFile(paths []string) string {
	newest := ""
	var newestMod time.Time
	for _, candidate := range paths {
		info, err := os.Stat(candidate)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if newest == "" || info.ModTime().After(newestMod) {
			newest = candidate
			newestMod = info.ModTime()
		}
	}
	return newest
}

// FindMemoryTarget locates the memory file the running client reads back.
// WorkBuddy: the per-account user-<uid>-personal/MEMORY.md under the resolved
// home (newest match when uid is empty), falling back to the CLI store's
// <uid>_memory.md envelope; ZCode/Qoder: the user-level AGENTS.md. nil when
// nothing matches (never a guess).
func FindMemoryTarget(platform, uid string) *Target {
	if platform == "" {
		platform = "workbuddy"
	}
	layout, ok := LayoutFor(platform)
	if !ok {
		return nil
	}
	if layout.Platform == "workbuddy" {
		homeName := layout.resolveHome()
		if homeName != "" {
			home := filepath.Join(ClientHome(), filepath.FromSlash(homeName))
			if uid != "" {
				candidate := filepath.Join(home, "user-"+uid+"-personal", layout.SystemFile)
				if isRegularFile(candidate) {
					return &Target{Path: candidate, Storage: layout.Storage, Platform: layout.Platform}
				}
			} else {
				matches, _ := filepath.Glob(filepath.Join(home, "user-*-personal", layout.SystemFile))
				if newest := newestFile(matches); newest != "" {
					return &Target{Path: newest, Storage: layout.Storage, Platform: layout.Platform}
				}
			}
		}
		legacy := MemoryRoot()
		if info, err := os.Stat(legacy); err == nil && info.IsDir() {
			if uid != "" {
				candidate := filepath.Join(legacy, uid+"_memory.md")
				if isRegularFile(candidate) {
					return &Target{Path: candidate, Storage: "profile", Platform: layout.Platform}
				}
			}
			matches, _ := filepath.Glob(filepath.Join(legacy, "*_memory.md"))
			if newest := newestFile(matches); newest != "" {
				return &Target{Path: newest, Storage: "profile", Platform: layout.Platform}
			}
		}
		return nil
	}
	if layout.Home == "" {
		return nil
	}
	candidate := filepath.Join(ClientHome(), filepath.FromSlash(layout.Home), layout.SystemFile)
	if isRegularFile(candidate) {
		return &Target{Path: candidate, Storage: layout.Storage, Platform: layout.Platform}
	}
	return nil
}

// FindMemoryFile is FindMemoryTarget reduced to the path ("" when absent).
func FindMemoryFile(uid, platform string) string {
	target := FindMemoryTarget(platform, uid)
	if target == nil {
		return ""
	}
	return target.Path
}

// IsOversized reports whether path is a regular file larger than ArchiveChars.
func IsOversized(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	return info.Size() > ArchiveChars
}

func nowString(moment time.Time) string {
	utc := moment.UTC()
	return utc.Format("2006-01-02T15:04:05.") + fmt.Sprintf("%03dZ", utc.Nanosecond()/1e6)
}

// timeNow is swappable in tests so written stamps are deterministic.
var timeNow = time.Now

func copyFile(source, target string) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil {
		return err
	}
	output, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(output, input); err != nil {
		output.Close()
		return err
	}
	if err := output.Close(); err != nil {
		return err
	}
	return os.Chtimes(target, info.ModTime(), info.ModTime())
}

// ArchiveOversized copies an oversized profile aside verbatim and leaves an
// INDEX.md pointing at it. The original keeps its name and bytes; daily logs
// are the caller's to exclude. nil when the file is not oversized or the copy
// failed. now zero means time.Now().
func ArchiveOversized(path string, now time.Time) map[string]any {
	if !IsOversized(path) {
		return nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	base := filepath.Base(path)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	archive := filepath.Join(filepath.Dir(path), stem+"."+now.Format("20060102-150405")+ArchiveSuffix)
	if err := copyFile(path, archive); err != nil {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	size := info.Size()
	index := WriteIndex(filepath.Dir(path), archive)
	indexText := ""
	if index != "" {
		indexText = index
	}
	return map[string]any{
		"ok":       true,
		"archived": archive,
		"bytes":    size,
		"index":    indexText,
	}
}

// WriteIndex regenerates INDEX.md from the directory listing so it lists every
// *<ArchiveSuffix> file plus extra when given. Returns the index path, or ""
// when there is nothing to index or writing failed.
func WriteIndex(directory, extra string) string {
	matches, err := filepath.Glob(filepath.Join(directory, "*"+ArchiveSuffix))
	if err != nil {
		matches = nil
	}
	sort.Strings(matches)
	archives := append([]string{}, matches...)
	if extra != "" {
		found := false
		for _, item := range archives {
			if item == extra {
				found = true
				break
			}
		}
		if !found {
			archives = append(archives, extra)
		}
	}
	if len(archives) == 0 {
		return ""
	}
	lines := []string{
		"# 记忆索引",
		"",
		"> 以下文件因过大被客户端截断，已原样归档。需要细节时再打开，不要整份读入。",
		"",
	}
	for _, item := range archives {
		size := int64(0)
		if info, err := os.Stat(item); err == nil {
			size = info.Size()
		}
		lines = append(lines, fmt.Sprintf("- `%s`（%d 字节）", filepath.Base(item), size))
	}
	lines = append(lines, "")
	target := filepath.Join(directory, IndexName)
	if err := os.WriteFile(target, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		return ""
	}
	return target
}

var rawEnvelope = regexp.MustCompile(`(?s)<!-- RAW_JSON_START\s*(\{.*?\})\s*RAW_JSON_END -->`)

// splitLinesKeepEnds splits like Python's str.splitlines(keepends=True) for
// LF / CRLF input: each line keeps its terminator, a trailing terminator does
// not produce an empty final line.
func splitLinesKeepEnds(raw string) []string {
	lines := []string{}
	start := 0
	for index := 0; index < len(raw); index++ {
		if raw[index] == '\n' {
			lines = append(lines, raw[start:index+1])
			start = index + 1
		}
	}
	if start < len(raw) {
		lines = append(lines, raw[start:])
	}
	return lines
}

// markdownSpan returns the line indices of the gateway-owned section: the
// "## 记忆（网关维护）" heading line through (exclusive) the next "## " line.
func markdownSpan(raw string) (int, int, bool) {
	lines := splitLinesKeepEnds(raw)
	start := -1
	for index, line := range lines {
		if strings.TrimSpace(line) == MarkdownSection {
			start = index
			break
		}
	}
	if start < 0 {
		return 0, 0, false
	}
	end := len(lines)
	for index := start + 1; index < len(lines); index++ {
		if strings.HasPrefix(lines[index], "## ") {
			end = index
			break
		}
	}
	return start, end, true
}

func safeRead(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(raw)
}

// ReadBlock is the memory text currently stored in path, or "". An empty
// storage sniffs the file: a RAW_JSON trailer means the CLI profile envelope
// (memoryBlock), anything else is Markdown whose gateway section is returned.
func ReadBlock(path, storage string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	text := string(raw)
	if storage == "" || storage == "profile" {
		if match := rawEnvelope.FindStringSubmatch(text); match != nil {
			var data any
			if err := json.Unmarshal([]byte(match[1]), &data); err != nil {
				data = map[string]any{}
			}
			if object, ok := data.(map[string]any); ok {
				if block, ok := object["memoryBlock"].(string); ok {
					return block
				}
			}
		}
		if storage == "profile" {
			return ""
		}
	}
	start, end, ok := markdownSpan(text)
	if !ok {
		return ""
	}
	lines := splitLinesKeepEnds(text)
	return strings.Trim(strings.Join(lines[start+1:end], ""), "\n")
}

func jsonIndentNoEscape(value any) (string, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buffer.String(), "\n"), nil
}

type profilePayload struct {
	UID         string `json:"uid"`
	MemoryBlock string `json:"memoryBlock"`
	UpdatedAt   string `json:"updatedAt"`
}

// WriteBlock writes text into the client's memory file in that file's own
// format. "profile" rewrites the CLI envelope whole; "markdown" replaces or
// appends only the gateway-owned section and keeps every other byte. A
// missing file is refused, the previous content is copied to <path>.bak
// first, and the result carries ok/path/backup/chars/updated_at/storage or
// ok=false with a reason.
func WriteBlock(path, text, uid, storage string) map[string]any {
	if !isRegularFile(path) {
		return map[string]any{"ok": false, "reason": "memory file not found", "path": path}
	}
	body := strings.TrimSpace(text)
	mode := storage
	if mode == "" {
		if strings.Contains(safeRead(path), RawStart) {
			mode = "profile"
		} else {
			mode = "markdown"
		}
	}
	stamp := nowString(timeNow())

	backup := path + ".bak"
	if err := copyFile(path, backup); err != nil {
		return map[string]any{"ok": false, "reason": "backup failed: " + err.Error(), "path": path}
	}

	var content string
	if mode == "profile" {
		if uid == "" {
			uid = strings.ReplaceAll(filepath.Base(path), "_memory.md", "")
		}
		payload, err := jsonIndentNoEscape(profilePayload{UID: uid, MemoryBlock: body, UpdatedAt: stamp})
		if err != nil {
			return map[string]any{"ok": false, "reason": "write failed: " + err.Error(), "path": path}
		}
		content = "# User Memory Profile\n" +
			"> Last updated: " + stamp + "\n" +
			"> Version: 0\n" +
			"\n" +
			BlockHeader + "\n" +
			"\n" +
			body + "\n" +
			"\n" +
			"---\n" +
			"\n" +
			RawStart + "\n" +
			payload + "\n" +
			RawEnd + "\n"
	} else {
		raw := safeRead(path)
		section := MarkdownSection + "\n\n" + body + "\n"
		start, end, ok := markdownSpan(raw)
		if !ok {
			base := strings.TrimRight(raw, "\n")
			prefix := ""
			if base != "" {
				prefix = base + "\n\n"
			}
			content = prefix + section
		} else {
			lines := splitLinesKeepEnds(raw)
			head := strings.Join(lines[:start], "")
			tail := strings.Join(lines[end:], "")
			joining := tail
			if tail != "" && !strings.HasPrefix(tail, "\n") {
				joining = "\n" + tail
			}
			content = head + section + joining
		}
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return map[string]any{"ok": false, "reason": "write failed: " + err.Error(), "path": path}
	}
	return map[string]any{
		"ok":         true,
		"path":       path,
		"backup":     backup,
		"chars":      len([]rune(body)),
		"updated_at": stamp,
		"storage":    mode,
	}
}
