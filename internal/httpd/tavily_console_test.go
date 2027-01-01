package httpd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/providers/tavily"
)

const (
	tavilyGoodA = "good-aaaaaaaaaaaaaaaaaaaa"
	tavilyGoodB = "good-bbbbbbbbbbbbbbbbbbbb"
	tavilyBad   = "badkey-cccccccccccccccccc"
	tavilyGhost = "ghost-dddddddddddddddddddd"
)

// tavilyConsoleFixture points the key/state files at a temp dir and the
// official usage endpoint at a local fake. Tokens starting with "good" read
// as a healthy Researcher plan; "badkey" answers 401.
func tavilyConsoleFixture(t *testing.T, keyFile map[string]any) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "tavily.json")
	t.Setenv(tavily.KeyFileEnv, path)
	t.Setenv(tavily.StateEnv, "")
	t.Setenv(tavily.KeyEnv, "")
	tavily.ResetPool()
	t.Cleanup(tavily.ResetPool)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/usage" {
			http.NotFound(w, r)
			return
		}
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		switch {
		case strings.HasPrefix(token, "good"):
			_, _ = w.Write([]byte(`{"key":{"usage":12,"limit":1000,"search_usage":10,"crawl_usage":1},"account":{"current_plan":"Researcher","plan_usage":12,"plan_limit":1000,"paygo_limit":null}}`))
		case strings.HasPrefix(token, "badkey"):
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	t.Cleanup(server.Close)
	previous := tavily.UsageURL
	tavily.UsageURL = server.URL + "/usage"
	t.Cleanup(func() { tavily.UsageURL = previous })

	if keyFile != nil {
		raw, err := json.Marshal(keyFile)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func readTavilyFile(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read key file: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("key file is not JSON: %v (%s)", err, raw)
	}
	return doc
}

func detailOf(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("body is not JSON: %v (%s)", err, rec.Body.String())
	}
	detail, _ := doc["detail"].(string)
	return detail
}

func nonLoopback(t *testing.T, srv *Server, method, path, body string) int {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "10.1.2.3:5555"
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec.Code
}

// TestConsoleTavilySidesOfficialWithLocal: GET /api/console/tavily reports the
// official reading beside the local counter without normalising them; an
// official read without usage+limit falls back to the local remaining and
// says so, a removed key still in the cached local table is listed as
// orphaned, and the plan comes from the first official row that named one.
func TestConsoleTavilySidesOfficialWithLocal(t *testing.T) {
	path := tavilyConsoleFixture(t, map[string]any{"api_keys": []string{tavilyGoodA, tavilyBad, tavilyGhost}})
	// The process pool caches the first read (three keys); the file then
	// shrinks to two without resetting the pool, so the ghost is local-only.
	_ = tavily.Pool().Snapshot()
	raw, _ := json.Marshal(map[string]any{
		"api_keys": []string{tavilyGoodA, tavilyBad},
		"notes":    map[string]string{tavilyGoodA: "主账号"},
	})
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	srv, _ := newSettingsServer(t)
	rec := do(t, srv, "GET", "/api/console/tavily", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	if payload["count"].(float64) != 2 || payload["healthy"].(float64) != 1 || payload["plan"] != "Researcher" {
		t.Fatalf("summary = %#v", payload)
	}
	// 988 official remaining for the good key + 1000 local remaining for the
	// failed read.
	if payload["total_remaining"].(float64) != 1988 {
		t.Fatalf("total_remaining = %v", payload["total_remaining"])
	}
	orphaned := payload["orphaned"].([]any)
	if len(orphaned) != 1 || orphaned[0] != tavily.MaskKey(tavilyGhost) {
		t.Fatalf("orphaned = %#v", orphaned)
	}
	rows := payload["keys"].([]any)
	first := rows[0].(map[string]any)
	if first["masked"] != tavily.MaskKey(tavilyGoodA) || first["key"] != tavily.MaskKey(tavilyGoodA) || first["note"] != "主账号" {
		t.Fatalf("first row identity = %#v", first)
	}
	if first["remaining"].(float64) != 988 || first["remaining_source"] != "official" {
		t.Fatalf("first row remaining = %#v", first)
	}
	if first["used"].(float64) != 0 || first["quota"].(float64) != 1000 {
		t.Fatalf("first row local counters = %#v", first)
	}
	official := first["official"].(map[string]any)
	if official["ok"] != true || official["usage"].(float64) != 12 || official["limit"].(float64) != 1000 || official["plan"] != "Researcher" {
		t.Fatalf("first row official = %#v", official)
	}
	second := rows[1].(map[string]any)
	if second["masked"] != tavily.MaskKey(tavilyBad) || second["note"] != "" {
		t.Fatalf("second row = %#v", second)
	}
	if second["remaining"].(float64) != 1000 || second["remaining_source"] != "local" {
		t.Fatalf("failed official read must fall back to local: %#v", second)
	}
	secondOfficial := second["official"].(map[string]any)
	if secondOfficial["ok"] != false || secondOfficial["error"] != "401 无效或已撤销" || secondOfficial["remaining"] != nil {
		t.Fatalf("second row official = %#v", secondOfficial)
	}
	// The whole file is loopback-only.
	if code := nonLoopback(t, srv, "GET", "/api/console/tavily", ""); code != http.StatusForbidden {
		t.Fatalf("non-loopback GET = %d", code)
	}
}

// TestConsoleTavilyAddKeyValidatesBeforeWriting: malformed bodies and blank
// keys are 400, a key already present is 409, a key the official endpoint
// rejects is 400 with the reading's reason and never touches the file, and a
// healthy key is appended while the existing notes survive.
func TestConsoleTavilyAddKeyValidatesBeforeWriting(t *testing.T) {
	path := tavilyConsoleFixture(t, map[string]any{
		"api_keys": []string{tavilyGoodA},
		"notes":    map[string]string{tavilyGoodA: "keep me"},
	})
	srv, _ := newSettingsServer(t)

	for _, body := range []string{`{oops`, `[1,2]`, ``} {
		rec := do(t, srv, "POST", "/api/console/tavily/keys", body)
		if rec.Code != http.StatusBadRequest || detailOf(t, rec) != "需要 JSON 请求体" {
			t.Errorf("body %q: status=%d body=%s", body, rec.Code, rec.Body.String())
		}
	}
	rec := do(t, srv, "POST", "/api/console/tavily/keys", `{"key":"   "}`)
	if rec.Code != http.StatusBadRequest || detailOf(t, rec) != "key 不能为空" {
		t.Fatalf("blank key: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, srv, "POST", "/api/console/tavily/keys", `{"key":"`+tavilyGoodA+`"}`)
	if rec.Code != http.StatusConflict || detailOf(t, rec) != "这个 key 已经在池子里了" {
		t.Fatalf("duplicate: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, srv, "POST", "/api/console/tavily/keys", `{"key":"  `+tavilyBad+`  "}`)
	if rec.Code != http.StatusBadRequest || detailOf(t, rec) != "这个 key 验证不通过，未加入：401 无效或已撤销" {
		t.Fatalf("rejected key: %d %s", rec.Code, rec.Body.String())
	}
	doc := readTavilyFile(t, path)
	if !reflect.DeepEqual(doc["api_keys"], []any{tavilyGoodA}) {
		t.Fatalf("file changed by a rejected key: %#v", doc)
	}
	if notes := doc["notes"].(map[string]any); notes[tavilyGoodA] != "keep me" {
		t.Fatalf("notes lost: %#v", doc)
	}

	rec = do(t, srv, "POST", "/api/console/tavily/keys", `{"key":" `+tavilyGoodB+` "}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("add: %d %s", rec.Code, rec.Body.String())
	}
	var added map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &added)
	if added["ok"] != true || added["count"].(float64) != 2 || added["usage"].(float64) != 12 || added["limit"].(float64) != 1000 || added["plan"] != "Researcher" {
		t.Fatalf("add response = %#v", added)
	}
	doc = readTavilyFile(t, path)
	if !reflect.DeepEqual(doc["api_keys"], []any{tavilyGoodA, tavilyGoodB}) {
		t.Fatalf("api_keys = %#v", doc["api_keys"])
	}
	if notes := doc["notes"].(map[string]any); notes[tavilyGoodA] != "keep me" || len(notes) != 1 {
		t.Fatalf("notes after add = %#v", doc["notes"])
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("temp file left behind: %v", err)
	}
	// The pool was reset: the new key is visible to the request path at once.
	if got := tavily.LoadKeys(); !reflect.DeepEqual(got, []string{tavilyGoodA, tavilyGoodB}) {
		t.Fatalf("LoadKeys after add = %v", got)
	}
	if rows := tavily.Pool().Snapshot(); len(rows) != 2 {
		t.Fatalf("cached pool not reset: %d rows", len(rows))
	}
	if code := nonLoopback(t, srv, "POST", "/api/console/tavily/keys", `{"key":"x"}`); code != http.StatusForbidden {
		t.Fatalf("non-loopback add = %d", code)
	}
}

// TestConsoleTavilyNotesAndRemoveByMaskedName: notes are keyed by the masked
// name (the full key never returns to the front end), trimmed and capped at
// 120 characters, an empty note removes the label; delete matches by masked
// name, refuses an unknown one with 404, and keeps the remaining notes.
func TestConsoleTavilyNotesAndRemoveByMaskedName(t *testing.T) {
	path := tavilyConsoleFixture(t, map[string]any{
		"api_keys": []string{tavilyGoodA, tavilyGoodB},
		"notes":    map[string]string{tavilyGoodA: "primary"},
	})
	srv, _ := newSettingsServer(t)
	maskedA, maskedB := tavily.MaskKey(tavilyGoodA), tavily.MaskKey(tavilyGoodB)

	if rec := do(t, srv, "POST", "/api/console/tavily/notes", `not json`); rec.Code != http.StatusBadRequest || detailOf(t, rec) != "需要 JSON 请求体" {
		t.Fatalf("bad body: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(t, srv, "POST", "/api/console/tavily/notes", `{"note":"x"}`); rec.Code != http.StatusBadRequest || detailOf(t, rec) != "需要 masked" {
		t.Fatalf("missing masked: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(t, srv, "POST", "/api/console/tavily/notes", `{"masked":"good-...nope","note":"x"}`); rec.Code != http.StatusNotFound || detailOf(t, rec) != "没有匹配的 key" {
		t.Fatalf("unknown masked: %d %s", rec.Code, rec.Body.String())
	}
	rec := do(t, srv, "POST", "/api/console/tavily/notes", `{"masked":"`+maskedB+`","note":"  backup key  "}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("note set: %d %s", rec.Code, rec.Body.String())
	}
	var noteResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &noteResp)
	if noteResp["ok"] != true || noteResp["masked"] != maskedB || noteResp["note"] != "backup key" {
		t.Fatalf("note response = %#v", noteResp)
	}
	doc := readTavilyFile(t, path)
	notes := doc["notes"].(map[string]any)
	if notes[tavilyGoodA] != "primary" || notes[tavilyGoodB] != "backup key" || len(notes) != 2 {
		t.Fatalf("notes after set = %#v", notes)
	}
	// A long note is cut to 120 characters; an empty note removes the label.
	long := strings.Repeat("长", 130)
	rec = do(t, srv, "POST", "/api/console/tavily/notes", `{"masked":"`+maskedB+`","note":"`+long+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("long note: %d %s", rec.Code, rec.Body.String())
	}
	notes = readTavilyFile(t, path)["notes"].(map[string]any)
	if got := []rune(notes[tavilyGoodB].(string)); len(got) != 120 {
		t.Fatalf("long note rune length = %d", len(got))
	}
	rec = do(t, srv, "POST", "/api/console/tavily/notes", `{"masked":"`+maskedB+`","note":""}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("clear note: %d %s", rec.Code, rec.Body.String())
	}
	var cleared map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &cleared)
	if cleared["ok"] != true || cleared["masked"] != maskedB || cleared["note"] != "" {
		t.Fatalf("clear note response = %#v", cleared)
	}
	notes = readTavilyFile(t, path)["notes"].(map[string]any)
	if _, found := notes[tavilyGoodB]; found || notes[tavilyGoodA] != "primary" || len(notes) != 1 {
		t.Fatalf("notes after clear = %#v", notes)
	}

	if rec := do(t, srv, "DELETE", "/api/console/tavily/keys", ""); rec.Code != http.StatusBadRequest || detailOf(t, rec) != "需要 masked 参数" {
		t.Fatalf("missing masked: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(t, srv, "DELETE", "/api/console/tavily/keys?masked=good-...nope", ""); rec.Code != http.StatusNotFound || detailOf(t, rec) != "没有匹配的 key" {
		t.Fatalf("unknown masked: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, srv, "DELETE", "/api/console/tavily/keys?masked="+maskedB, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
	var removed map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &removed)
	if removed["ok"] != true || removed["removed"].(float64) != 1 || removed["count"].(float64) != 1 {
		t.Fatalf("delete response = %#v", removed)
	}
	doc = readTavilyFile(t, path)
	if !reflect.DeepEqual(doc["api_keys"], []any{tavilyGoodA}) {
		t.Fatalf("api_keys after delete = %#v", doc["api_keys"])
	}
	if kept := doc["notes"].(map[string]any); kept[tavilyGoodA] != "primary" || len(kept) != 1 {
		t.Fatalf("notes after delete = %#v", doc["notes"])
	}
	if got := tavily.LoadKeys(); !reflect.DeepEqual(got, []string{tavilyGoodA}) {
		t.Fatalf("LoadKeys after delete = %v", got)
	}
	if code := nonLoopback(t, srv, "DELETE", "/api/console/tavily/keys?masked="+maskedA, ""); code != http.StatusForbidden {
		t.Fatalf("non-loopback delete = %d", code)
	}
	if code := nonLoopback(t, srv, "POST", "/api/console/tavily/notes", `{"masked":"`+maskedA+`","note":"x"}`); code != http.StatusForbidden {
		t.Fatalf("non-loopback note = %d", code)
	}
}
