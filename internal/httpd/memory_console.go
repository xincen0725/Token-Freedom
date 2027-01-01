package httpd

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/memory"
)

// fileSizeOnDisk is the legacy _file_size: bytes on disk, or 0 when the file
// vanished between listing and reporting.
func fileSizeOnDisk(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

func isFileOnDisk(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// handleConsoleMemoryState mirrors legacy console_memory_state
// (GET /api/console/memory?platform=): what the console needs to show the
// memory panel — display paths and resolved on-disk paths, which files exist
// and which are oversized, one row per client layout (its target file, how it
// may be written, size on disk, paths, existence and per-file oversized
// flags), the operator-enabled flag, and the clients that get no memory block
// with the reason why.
func (s *Server) handleConsoleMemoryState(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	platform := queryLast(r, "platform")
	projectRoot, systemOverride, enabled := s.Settings.MemoryConsole()

	paths := memory.MemoryPaths(platform, systemOverride, time.Time{})
	resolved := paths.Absolute(projectRoot)
	fallback := memory.FallbackPaths(time.Time{})
	fallbackResolved := fallback.Absolute(memory.GatewayRoot())
	found := memory.FindMemoryTarget(platform, "")

	oversized := map[string]any{}
	for key, value := range resolved {
		oversized[key] = memory.IsOversized(value)
	}

	layouts := []map[string]any{}
	for _, layout := range memory.Layouts() {
		item := memory.MemoryPaths(layout.Platform, systemOverride, time.Time{})
		real := item.Absolute(projectRoot)
		target := memory.FindMemoryTarget(layout.Platform, "")
		exists := map[string]any{}
		layoutOversized := map[string]any{}
		for key, value := range real {
			exists[key] = isFileOnDisk(value)
			if key != "today" {
				layoutOversized[key] = memory.IsOversized(value)
			}
		}
		targetPath := ""
		targetStorage := ""
		targetBytes := int64(0)
		if target != nil {
			targetPath = target.Path
			targetStorage = target.Storage
			targetBytes = fileSizeOnDisk(target.Path)
		}
		layouts = append(layouts, map[string]any{
			"platform":     layout.Platform,
			"label":        layout.Label,
			"basis":        layout.Basis,
			"daily":        layout.Daily,
			"target":       targetPath,
			"storage":      targetStorage,
			"writable":     target != nil,
			"target_bytes": targetBytes,
			"paths":        item.AsDict(),
			"resolved":     real,
			"exists":       exists,
			"oversized":    layoutOversized,
		})
	}

	clientFile := ""
	clientBlock := ""
	clientStorage := ""
	clientBytes := int64(0)
	if found != nil {
		clientFile = found.Path
		clientBlock = memory.ReadBlock(found.Path, found.Storage)
		clientStorage = found.Storage
		clientBytes = fileSizeOnDisk(found.Path)
	}

	noMemory := []map[string]any{}
	for _, name := range memory.NoMemoryPlatforms {
		noMemory = append(noMemory, map[string]any{
			"platform": name,
			"label":    name,
			"reason":   memory.NoMemoryReasons[name],
		})
	}

	existing := map[string]any{}
	for key, value := range resolved {
		existing[key] = isFileOnDisk(value)
	}

	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{
		"paths":             paths.AsDict(),
		"resolved":          resolved,
		"exists":            existing,
		"fallback":          fallback.AsDict(),
		"fallback_resolved": fallbackResolved,
		"oversized":         oversized,
		"archive_chars":     memory.ArchiveChars,
		"client_file":       clientFile,
		"client_block":      clientBlock,
		"client_bytes":      clientBytes,
		"client_storage":    clientStorage,
		"layouts":           layouts,
		"no_memory":         noMemory,
		"enabled":           enabled,
	})
}

// handleConsoleMemoryArchive mirrors legacy console_memory_archive
// (POST /api/console/memory/archive): archive an oversized profile
// ({"target": "system"|"project", "platform": "..."}) and leave an index
// pointing at it. The daily log is refused; a missing file is 404; a file
// under the threshold answers ok=false with the reason, not an error.
func (s *Server) handleConsoleMemoryArchive(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	payload, ok := readMemoryJSONBody(w, r)
	if !ok {
		return
	}
	target := strings.ToLower(strings.TrimSpace(pyTrim(payload["target"])))
	if target != "system" && target != "project" {
		writeHTTPException(w, http.StatusBadRequest, "target 只能是 system 或 project（当天记忆不归档）")
		return
	}
	projectRoot, systemOverride, _ := s.Settings.MemoryConsole()
	paths := memory.MemoryPaths(pyTrim(payload["platform"]), systemOverride, time.Time{})
	resolved := paths.Absolute(projectRoot)
	victim := resolved[target]
	if !isFileOnDisk(victim) {
		writeHTTPException(w, http.StatusNotFound, fmt.Sprintf("文件不存在：%s", victim))
		return
	}
	result := memory.ArchiveOversized(victim, time.Time{})
	if result == nil {
		w.Header().Set("Content-Type", "application/json")
		writeJSON(w, map[string]any{
			"ok":     false,
			"reason": "未超过阈值，无需归档",
			"path":   victim,
			"limit":  memory.ArchiveChars,
		})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, result)
}

// handleConsoleMemoryWrite mirrors legacy console_memory_write
// (POST /api/console/memory/write): write a block back to the memory file of
// the client the panel is showing. Append is the default; replace is explicit;
// the platform decides which file and which storage format.
func (s *Server) handleConsoleMemoryWrite(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	payload, ok := readMemoryJSONBody(w, r)
	if !ok {
		return
	}
	text := strings.TrimSpace(pyTrim(payload["text"]))
	if text == "" {
		writeHTTPException(w, http.StatusBadRequest, "记忆内容不能为空")
		return
	}
	mode := "append"
	if raw := pyTrim(payload["mode"]); raw != "" {
		mode = strings.ToLower(raw)
	}
	if mode != "append" && mode != "replace" {
		writeHTTPException(w, http.StatusBadRequest, "mode 只能是 append 或 replace")
		return
	}
	platform := pyTrim(payload["platform"])
	uid := pyTrim(payload["uid"])
	target := memory.FindMemoryTarget(platform, uid)
	if target == nil {
		name := platform
		if layout, found := memory.LayoutFor(platformOrDefault(platform)); found {
			name = layout.Label
		}
		writeHTTPException(w, http.StatusNotFound, fmt.Sprintf("未找到 %s 的记忆文件（先在客户端登录一次，或该客户端无文件式记忆）", name))
		return
	}
	body := text
	if mode == "append" {
		existing := strings.TrimSpace(memory.ReadBlock(target.Path, target.Storage))
		if existing != "" {
			body = strings.TrimSpace(existing + "\n" + text)
		}
	}
	result := memory.WriteBlock(target.Path, body, "", target.Storage)
	result["mode"] = mode
	result["platform"] = target.Platform
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, result)
}

// readMemoryJSONBody mirrors the memory endpoints' request.json() guard: a
// missing, unparsable or non-object body answers 400 "请求体必须是 JSON".
func readMemoryJSONBody(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	var payload map[string]any
	if r.Body == nil {
		writeHTTPException(w, http.StatusBadRequest, "请求体必须是 JSON")
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeHTTPException(w, http.StatusBadRequest, "请求体必须是 JSON")
		return nil, false
	}
	if err := json.Unmarshal(raw, &payload); err != nil || payload == nil {
		writeHTTPException(w, http.StatusBadRequest, "请求体必须是 JSON")
		return nil, false
	}
	return payload, true
}

// platformOrDefault mirrors legacy `layout_for(platform or "workbuddy")`.
func platformOrDefault(platform string) string {
	if platform == "" {
		return "workbuddy"
	}
	return platform
}
