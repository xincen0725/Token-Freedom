package httpd

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/xincen0725/token-freedom/internal/providers/tavily"
)

// handleConsoleTavily mirrors legacy console_tavily (GET /api/console/tavily):
// the official account-level usage read from Tavily's /usage sits beside the
// gateway's local per-key counters. The two are two different measurements
// and are never normalised into one; the row names the source it used for
// "remaining" (official when the read returned usage+limit, else local).
func (s *Server) handleConsoleTavily(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	keys := tavily.LoadKeys()
	notes := tavily.LoadNotes()
	readings := tavily.ReadAll(keys)
	official := map[string]tavily.KeyReading{}
	for _, reading := range readings {
		official[reading.Masked] = reading
	}
	local := map[string]map[string]any{}
	for _, row := range tavily.Pool().Snapshot() {
		if name, ok := row["key"].(string); ok {
			local[name] = row
		}
	}

	rows := make([]map[string]any, 0, len(keys))
	for index, key := range keys {
		reading := readings[index]
		name := reading.Masked
		row := map[string]any{}
		for field, value := range local[name] {
			row[field] = value
		}
		row["masked"] = name
		row["note"] = notes[key]
		row["official"] = reading.AsDict()
		if remaining := reading.Remaining(); remaining != nil {
			row["remaining"] = *remaining
			row["remaining_source"] = "official"
		} else {
			row["remaining_source"] = "local"
		}
		rows = append(rows, row)
	}

	orphaned := []string{}
	for name := range local {
		if _, found := official[name]; !found {
			orphaned = append(orphaned, name)
		}
	}

	healthy := 0
	totalRemaining := 0
	plan := ""
	for _, row := range rows {
		officialRow, _ := row["official"].(map[string]any)
		if ok, _ := officialRow["ok"].(bool); ok {
			healthy++
		}
		if remaining, ok := row["remaining"].(int); ok {
			totalRemaining += remaining
		} else if remaining, ok := row["remaining"].(int64); ok {
			totalRemaining += int(remaining)
		}
		if plan == "" {
			if text, ok := officialRow["plan"].(string); ok && text != "" {
				plan = text
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{
		"keys":            rows,
		"count":           len(rows),
		"healthy":         healthy,
		"orphaned":        orphaned,
		"total_remaining": totalRemaining,
		"plan":            plan,
	})
}

// readConsoleJSONBody decodes the request body as a JSON object; a body that
// is missing, not JSON, or not an object is a 400 "需要 JSON 请求体".
func readConsoleJSONBody(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	if r.Body == nil {
		writeHTTPException(w, http.StatusBadRequest, "需要 JSON 请求体")
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeHTTPException(w, http.StatusBadRequest, "需要 JSON 请求体")
		return nil, false
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil || body == nil {
		writeHTTPException(w, http.StatusBadRequest, "需要 JSON 请求体")
		return nil, false
	}
	return body, true
}

// pyTrim mirrors str(value or "").strip() for the JSON scalars a console body
// carries.
func pyTrim(value any) string {
	if !truthyJS(value) {
		return ""
	}
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case float64:
		if typed == float64(int64(typed)) {
			return strconv.FormatInt(int64(typed), 10)
		}
		return strings.TrimSpace(strconv.FormatFloat(typed, 'f', -1, 64))
	case bool:
		if typed {
			return "True"
		}
		return "False"
	}
	return strings.TrimSpace(strings.TrimSpace(pyLabelStr(value)))
}

// handleConsoleTavilyAddKey mirrors legacy console_tavily_add_key
// (POST /api/console/tavily/keys): validate the key against the official
// usage endpoint before it enters the pool; a key already present is 409, a
// key that fails validation is 400 with the reading's reason.
func (s *Server) handleConsoleTavilyAddKey(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	body, ok := readConsoleJSONBody(w, r)
	if !ok {
		return
	}
	key := pyTrim(body["key"])
	if key == "" {
		writeHTTPException(w, http.StatusBadRequest, "key 不能为空")
		return
	}
	existing := tavily.LoadKeys()
	for _, present := range existing {
		if present == key {
			writeHTTPException(w, http.StatusConflict, "这个 key 已经在池子里了")
			return
		}
	}
	reading := tavily.ReadAll([]string{key})[0]
	if !reading.Ok {
		writeHTTPException(w, http.StatusBadRequest, "这个 key 验证不通过，未加入："+reading.Error)
		return
	}
	if err := writeTavilyKeys(append(append([]string{}, existing...), key), tavily.LoadNotes()); err != nil {
		writeHTTPException(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{
		"ok":    true,
		"count": len(existing) + 1,
		"usage": optionalJSONInt(reading.Usage),
		"limit": optionalJSONInt(reading.Limit),
		"plan":  reading.Plan,
	})
}

func optionalJSONInt(value *int) any {
	if value == nil {
		return nil
	}
	return *value
}

// handleConsoleTavilyNote mirrors legacy console_tavily_note
// (POST /api/console/tavily/notes): the note is located by masked name (the
// full key never goes back to the front end); an empty note removes it.
func (s *Server) handleConsoleTavilyNote(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	body, ok := readConsoleJSONBody(w, r)
	if !ok {
		return
	}
	masked := pyTrim(body["masked"])
	if masked == "" {
		writeHTTPException(w, http.StatusBadRequest, "需要 masked")
		return
	}
	noteRunes := []rune(pyTrim(body["note"]))
	if len(noteRunes) > 120 {
		noteRunes = noteRunes[:120]
	}
	note := string(noteRunes)
	existing := tavily.LoadKeys()
	target := ""
	for _, key := range existing {
		if tavily.MaskKey(key) == masked {
			target = key
			break
		}
	}
	if target == "" {
		writeHTTPException(w, http.StatusNotFound, "没有匹配的 key")
		return
	}
	notes := tavily.LoadNotes()
	if note != "" {
		notes[target] = note
	} else {
		delete(notes, target)
	}
	if err := writeTavilyKeys(existing, notes); err != nil {
		writeHTTPException(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{"ok": true, "masked": masked, "note": note})
}

// handleConsoleTavilyRemoveKey mirrors legacy console_tavily_remove_key
// (DELETE /api/console/tavily/keys?masked=): match by masked name, 404 when
// nothing matched, notes of the remaining keys are kept.
func (s *Server) handleConsoleTavilyRemoveKey(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeErr(w, http.StatusForbidden, "console is loopback-only", "permission_error", "forbidden")
		return
	}
	wanted := strings.TrimSpace(queryLast(r, "masked"))
	if wanted == "" {
		writeHTTPException(w, http.StatusBadRequest, "需要 masked 参数")
		return
	}
	existing := tavily.LoadKeys()
	kept := make([]string, 0, len(existing))
	for _, key := range existing {
		if tavily.MaskKey(key) != wanted {
			kept = append(kept, key)
		}
	}
	if len(kept) == len(existing) {
		writeHTTPException(w, http.StatusNotFound, "没有匹配的 key")
		return
	}
	if err := writeTavilyKeys(kept, tavily.LoadNotes()); err != nil {
		writeHTTPException(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	writeJSON(w, map[string]any{
		"ok":      true,
		"removed": len(existing) - len(kept),
		"count":   len(kept),
	})
}

// writeTavilyKeys mirrors legacy _write_tavily_keys: the key file is one
// whole document ({"api_keys":[...], "notes":{...}}), replaced atomically
// through a temp file; keys are trimmed, de-duplicated in order, notes are
// kept only for keys still in the pool and only when non-empty; the cached
// pool is reset so the next call re-reads keys and counters.
func writeTavilyKeys(keys []string, notes map[string]string) error {
	seen := map[string]bool{}
	unique := []string{}
	for _, key := range keys {
		text := strings.TrimSpace(key)
		if text != "" && !seen[text] {
			seen[text] = true
			unique = append(unique, text)
		}
	}
	payload := map[string]any{"api_keys": unique}
	if notes != nil {
		kept := map[string]any{}
		for key, note := range notes {
			text := strings.TrimSpace(note)
			runes := []rune(text)
			if len(runes) > 120 {
				text = string(runes[:120])
			}
			if seen[key] && text != "" {
				kept[key] = text
			}
		}
		if len(kept) > 0 {
			payload["notes"] = kept
		}
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	path := tavily.KeyFile()
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	temp := tempKeyPath(path)
	if err := os.WriteFile(temp, raw, 0o644); err != nil {
		return err
	}
	if err := os.Rename(temp, path); err != nil {
		_ = os.Remove(temp)
		return err
	}
	tavily.ResetPool()
	return nil
}

// tempKeyPath mirrors pathlib's Path.with_suffix(".json.tmp"): the last suffix
// is replaced, or appended when the file has none.
func tempKeyPath(path string) string {
	ext := filepath.Ext(path)
	if ext == "" {
		return path + ".json.tmp"
	}
	return strings.TrimSuffix(path, ext) + ".json.tmp"
}
