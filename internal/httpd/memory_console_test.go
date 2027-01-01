package httpd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/memory"
)

const memoryConsoleEnvelope = "# User Memory Profile\n> Last updated: 2026-12-31T00:00:00.000Z\n> Version: 0\n\n## Memory Block\n\nold env block\n\n---\n\n<!-- RAW_JSON_START\n{\n  \"uid\": \"u7\",\n  \"memoryBlock\": \"old env block\",\n  \"updatedAt\": \"2026-12-31T00:00:00.000Z\"\n}\nRAW_JSON_END -->\n"

type memoryConsoleFixture struct {
	root, home, home2, legacy, gateway, project string
}

func writeMemFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newMemoryConsoleFixture isolates every memory location (client home, CLI
// store, gateway root) inside one temp dir and points the server's runtime
// settings at a fake project root.
func newMemoryConsoleFixture(t *testing.T, enabled bool) (*memoryConsoleFixture, *Server) {
	t.Helper()
	root := t.TempDir()
	f := &memoryConsoleFixture{
		root: root, home: filepath.Join(root, "home"), home2: filepath.Join(root, "home2"),
		legacy: filepath.Join(root, "legacy"), gateway: filepath.Join(root, "gateway"),
		project: filepath.Join(root, "project"),
	}
	for _, dir := range []string{f.home, f.home2, f.legacy, f.gateway, f.project} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("APIHUB_CLIENT_HOME", f.home)
	t.Setenv("APIHUB_MEMORY_ROOT", f.legacy)
	t.Setenv("APIHUB_GATEWAY_ROOT", f.gateway)
	// "~" expands through the OS home (pathlib.expanduser semantics), which on
	// Windows is USERPROFILE; pin it to the fixture so resolved system paths and
	// their existence flags never read the operator's real profile.
	t.Setenv("USERPROFILE", f.home)
	t.Setenv("HOME", f.home)
	srv, settings := newSettingsServer(t)
	settings.UpdateFrom(map[string]any{"memory_project_root": f.project, "memory_prompt_enabled": enabled})
	return f, srv
}

// TestConsoleMemoryStateReportsPathsTargetsAndLayouts: GET /api/console/memory
// answers display + resolved paths, existence and oversized flags per file,
// the client file the running client reads with its block and on-disk bytes,
// one layout row per memory-capable client, the no-memory reasons and the
// operator-enabled flag; ?platform= narrows the detailed paths and client file.
func TestConsoleMemoryStateReportsPathsTargetsAndLayouts(t *testing.T) {
	f, srv := newMemoryConsoleFixture(t, true)
	longProfile := "Lead\n## 记忆（网关维护）\n\nprofile body line\n\n## Tail\n" + strings.Repeat("z", 20010) + "\n"
	homeWorkbuddy := filepath.Join(f.home, ".workbuddy", "user-u1-personal", "MEMORY.md")
	homeZcode := filepath.Join(f.home, ".zcode", "AGENTS.md")
	homeQoder := filepath.Join(f.home, ".qoder", "AGENTS.md")
	projectWorkbuddy := filepath.Join(f.project, ".workbuddy", "memory", "MEMORY.md")
	writeMemFile(t, homeWorkbuddy, longProfile)
	writeMemFile(t, homeZcode, strings.Repeat("a", 20001))
	writeMemFile(t, homeQoder, "# Qoder instructions\n")
	writeMemFile(t, projectWorkbuddy, "project memory\n")
	writeMemFile(t, filepath.Join(f.gateway, "memory", "SYSTEM.md"), "fallback system\n")

	rec := do(t, srv, "GET", "/api/console/memory", "")
	if rec.Code != 200 {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	today := time.Now().Format("2006-01-02")
	paths := payload["paths"].(map[string]any)
	if paths["platform"] != "workbuddy" || paths["label"] != "WorkBuddy" || paths["daily"] != "1" ||
		paths["system"] != "~/.workbuddy/user-*-personal/MEMORY.md" || paths["project"] != ".workbuddy/memory/MEMORY.md" ||
		paths["today"] != ".workbuddy/memory/"+today+".md" {
		t.Fatalf("paths = %#v", paths)
	}
	resolved := payload["resolved"].(map[string]any)
	if resolved["system"] != filepath.Join(f.home, ".workbuddy", "user-*-personal", "MEMORY.md") ||
		resolved["project"] != projectWorkbuddy || resolved["today"] != filepath.Join(f.project, ".workbuddy", "memory", today+".md") {
		t.Fatalf("resolved = %#v", resolved)
	}
	// WorkBuddy's system path keeps the literal "user-*-personal" wildcard
	// (the per-account directory is discovered by find_memory_target), so the
	// literal file does not exist and is never reported oversized.
	exists := payload["exists"].(map[string]any)
	if exists["system"] != false || exists["project"] != true || exists["today"] != false {
		t.Fatalf("exists = %#v", exists)
	}
	oversized := payload["oversized"].(map[string]any)
	if oversized["system"] != false || oversized["project"] != false || oversized["today"] != false {
		t.Fatalf("oversized = %#v", oversized)
	}
	fallback := payload["fallback"].(map[string]any)
	if fallback["system"] != "memory/SYSTEM.md" || fallback["platform"] != "workbuddy" || fallback["daily"] != "1" {
		t.Fatalf("fallback = %#v", fallback)
	}
	fallbackResolved := payload["fallback_resolved"].(map[string]any)
	if fallbackResolved["system"] != filepath.Join(f.gateway, "memory", "SYSTEM.md") ||
		fallbackResolved["project"] != filepath.Join(f.gateway, "memory", "PROJECT.md") ||
		fallbackResolved["today"] != filepath.Join(f.gateway, "memory", today+".md") {
		t.Fatalf("fallback_resolved = %#v", fallbackResolved)
	}
	if payload["archive_chars"].(float64) != 20000 || payload["enabled"] != true {
		t.Fatalf("archive_chars/enabled = %v/%v", payload["archive_chars"], payload["enabled"])
	}
	if payload["client_file"] != homeWorkbuddy || payload["client_storage"] != "markdown" ||
		payload["client_block"] != "profile body line" || int(payload["client_bytes"].(float64)) != len(longProfile) {
		t.Fatalf("client = file %v storage %v block %q bytes %v", payload["client_file"], payload["client_storage"], payload["client_block"], payload["client_bytes"])
	}

	layouts := payload["layouts"].([]any)
	if len(layouts) != 3 {
		t.Fatalf("layouts = %d rows", len(layouts))
	}
	wb := layouts[0].(map[string]any)
	if wb["platform"] != "workbuddy" || wb["label"] != "WorkBuddy" || wb["daily"] != true || wb["writable"] != true ||
		wb["storage"] != "markdown" || wb["target"] != homeWorkbuddy || int(wb["target_bytes"].(float64)) != len(longProfile) ||
		!strings.HasPrefix(wb["basis"].(string), "[obs] 两个版本都按账号存放") {
		t.Fatalf("workbuddy layout = %#v", wb)
	}
	if wb["paths"].(map[string]any)["platform"] != "workbuddy" || wb["exists"].(map[string]any)["system"] != false {
		t.Fatalf("workbuddy layout paths/exists = %#v / %#v", wb["paths"], wb["exists"])
	}
	wbOversized := wb["oversized"].(map[string]any)
	if len(wbOversized) != 2 || wbOversized["system"] != false || wbOversized["project"] != false {
		t.Fatalf("workbuddy layout oversized = %#v", wbOversized)
	}
	if wb["resolved"].(map[string]any)["system"] != filepath.Join(f.home, ".workbuddy", "user-*-personal", "MEMORY.md") {
		t.Fatalf("workbuddy layout resolved = %#v", wb["resolved"])
	}
	zc := layouts[1].(map[string]any)
	if zc["platform"] != "zcode" || zc["label"] != "ZCode" || zc["daily"] != false || zc["writable"] != true ||
		zc["storage"] != "markdown" || zc["target"] != homeZcode || int(zc["target_bytes"].(float64)) != 20001 ||
		!strings.HasPrefix(zc["basis"].(string), "[obs] ZCode 逆向") {
		t.Fatalf("zcode layout = %#v", zc)
	}
	if zc["oversized"].(map[string]any)["system"] != true || zc["exists"].(map[string]any)["project"] != false {
		t.Fatalf("zcode layout oversized/exists = %#v / %#v", zc["oversized"], zc["exists"])
	}
	qd := layouts[2].(map[string]any)
	if qd["platform"] != "qoder" || qd["label"] != "Qoder" || qd["daily"] != false || qd["writable"] != true ||
		qd["target"] != homeQoder || !strings.HasPrefix(qd["basis"].(string), "[inf] Qoder 系统提示词") {
		t.Fatalf("qoder layout = %#v", qd)
	}
	if qd["oversized"].(map[string]any)["system"] != false {
		t.Fatalf("qoder layout oversized = %#v", qd["oversized"])
	}

	noMemory := payload["no_memory"].([]any)
	if len(noMemory) != 7 {
		t.Fatalf("no_memory = %d rows", len(noMemory))
	}
	first := noMemory[0].(map[string]any)
	if first["platform"] != "codearts" || first["label"] != "codearts" || first["reason"] != "归档未记录可写回的记忆文件" {
		t.Fatalf("no_memory[0] = %#v", first)
	}
	foundTrae := false
	for _, entry := range noMemory {
		row := entry.(map[string]any)
		if row["platform"] == "trae" {
			foundTrae = true
			if !strings.Contains(row["reason"].(string), "enable_inject_chat_memory_variables") {
				t.Fatalf("trae reason = %v", row["reason"])
			}
		}
	}
	if !foundTrae {
		t.Fatal("trae missing from no_memory")
	}

	// ?platform=zcode details that client while still listing every layout.
	rec = do(t, srv, "GET", "/api/console/memory?platform=zcode", "")
	var zcPayload map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &zcPayload)
	if zcPayload["paths"].(map[string]any)["platform"] != "zcode" || zcPayload["paths"].(map[string]any)["label"] != "ZCode" {
		t.Fatalf("zcode paths = %#v", zcPayload["paths"])
	}
	// The ZCode file is plain client prose with no gateway-owned section yet:
	// client_block is the block (empty), client_bytes is the whole file.
	if zcPayload["client_file"] != homeZcode || zcPayload["client_storage"] != "markdown" ||
		zcPayload["client_block"] != "" || int(zcPayload["client_bytes"].(float64)) != 20001 {
		t.Fatalf("zcode client = %v %v %v", zcPayload["client_file"], zcPayload["client_storage"], zcPayload["client_bytes"])
	}
	if len(zcPayload["layouts"].([]any)) != 3 {
		t.Fatal("layouts must stay complete when a platform is selected")
	}

	// The operator's system-file override wins over the platform convention.
	overridePath := filepath.Join(f.root, "override.md")
	writeMemFile(t, overridePath, "OVERRIDE\n## 记忆（网关维护）\n\noverride body\n")
	srv.Settings.UpdateFrom(map[string]any{"memory_system_file": overridePath})
	rec = do(t, srv, "GET", "/api/console/memory", "")
	var overridePayload map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &overridePayload)
	if overridePayload["resolved"].(map[string]any)["system"] != overridePath || overridePayload["exists"].(map[string]any)["system"] != true {
		t.Fatalf("override resolved/exists = %#v / %#v", overridePayload["resolved"], overridePayload["exists"])
	}
	if overridePayload["oversized"].(map[string]any)["system"] != false {
		t.Fatalf("override oversized = %#v", overridePayload["oversized"])
	}
	if overridePayload["client_file"] != homeWorkbuddy {
		t.Fatalf("override must not change the client target: %v", overridePayload["client_file"])
	}
	if code := nonLoopback(t, srv, "GET", "/api/console/memory", ""); code != 403 {
		t.Fatalf("non-loopback = %d", code)
	}
}

// TestConsoleMemoryArchiveCopiesOversizedProfileAndIndexes: archive copies an
// oversized profile verbatim, writes INDEX.md beside it and reports the paths;
// a small file answers ok=false with the reason; a missing file is 404 and
// the daily log target is refused with 400.
func TestConsoleMemoryArchiveCopiesOversizedProfileAndIndexes(t *testing.T) {
	f, srv := newMemoryConsoleFixture(t, true)
	bigAgents := "# Agents\n" + strings.Repeat("x", 21000)
	projectZcode := filepath.Join(f.project, ".zcode", "AGENTS.md")
	writeMemFile(t, projectZcode, bigAgents)
	projectWorkbuddy := filepath.Join(f.project, ".workbuddy", "memory", "MEMORY.md")
	writeMemFile(t, projectWorkbuddy, "small project memory\n")
	homeZcode := filepath.Join(f.home, ".zcode", "AGENTS.md")
	writeMemFile(t, homeZcode, "small home zcode\n")

	rec := do(t, srv, "POST", "/api/console/memory/archive", `{"target":"project","platform":"zcode"}`)
	if rec.Code != 200 {
		t.Fatalf("archive: %d %s", rec.Code, rec.Body.String())
	}
	var result map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &result)
	archived, _ := result["archived"].(string)
	if result["ok"] != true || int(result["bytes"].(float64)) != len(bigAgents) ||
		filepath.Dir(archived) != filepath.Join(f.project, ".zcode") ||
		!strings.HasPrefix(filepath.Base(archived), "AGENTS.") || !strings.HasSuffix(archived, ".archive.md") ||
		result["index"] != filepath.Join(f.project, ".zcode", "INDEX.md") {
		t.Fatalf("archive result = %#v", result)
	}
	if copied, err := os.ReadFile(archived); err != nil || string(copied) != bigAgents {
		t.Fatalf("archive copy differs: %v", err)
	}
	if original, _ := os.ReadFile(projectZcode); string(original) != bigAgents {
		t.Fatal("archive must not touch the original")
	}
	indexRaw, err := os.ReadFile(filepath.Join(f.project, ".zcode", "INDEX.md"))
	if err != nil {
		t.Fatalf("INDEX.md missing: %v", err)
	}
	wantLine := "- `" + filepath.Base(archived) + "`（" + strconv.Itoa(len(bigAgents)) + " 字节）"
	if !strings.HasPrefix(string(indexRaw), "# 记忆索引\n\n> 以下文件因过大被客户端截断，已原样归档。") || !strings.Contains(string(indexRaw), wantLine) {
		t.Fatalf("INDEX.md = %q, want line %q", indexRaw, wantLine)
	}

	// A file at or under the threshold is not an error, just not archived.
	rec = do(t, srv, "POST", "/api/console/memory/archive", `{"target":"project"}`)
	if rec.Code != 200 {
		t.Fatalf("small archive: %d %s", rec.Code, rec.Body.String())
	}
	var small map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &small)
	if small["ok"] != false || small["reason"] != "未超过阈值，无需归档" || small["path"] != projectWorkbuddy || small["limit"].(float64) != 20000 {
		t.Fatalf("small archive = %#v", small)
	}
	// A missing system file is 404 with the resolved path.
	missing := filepath.Join(f.home, ".qoder", "AGENTS.md")
	rec = do(t, srv, "POST", "/api/console/memory/archive", `{"target":"system","platform":"qoder"}`)
	if rec.Code != 404 || detailOf(t, rec) != "文件不存在："+missing {
		t.Fatalf("missing target: %d %s", rec.Code, rec.Body.String())
	}
	// The daily log is never archived.
	rec = do(t, srv, "POST", "/api/console/memory/archive", `{"target":"today"}`)
	if rec.Code != 400 || detailOf(t, rec) != "target 只能是 system 或 project（当天记忆不归档）" {
		t.Fatalf("today target: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, srv, "POST", "/api/console/memory/archive", `not json`)
	if rec.Code != 400 || detailOf(t, rec) != "请求体必须是 JSON" {
		t.Fatalf("bad body: %d %s", rec.Code, rec.Body.String())
	}
	if code := nonLoopback(t, srv, "POST", "/api/console/memory/archive", `{"target":"project"}`); code != 403 {
		t.Fatalf("non-loopback = %d", code)
	}
}

// TestConsoleMemoryWriteAppendsReplacesAndRewritesEnvelope: write appends by
// default (existing gateway block plus the new text), replace swaps the block
// while keeping the rest of the Markdown file; a CLI profile envelope is
// rewritten whole; backups are kept; malformed requests answer the legacy
// detail texts and an unknown/absent target is 404 with the client label.
func TestConsoleMemoryWriteAppendsReplacesAndRewritesEnvelope(t *testing.T) {
	f, srv := newMemoryConsoleFixture(t, true)
	homeWorkbuddy := filepath.Join(f.home, ".workbuddy", "user-u1-personal", "MEMORY.md")
	original := "Top\n\n## 记忆（网关维护）\n\nold line\n\n## Bottom\nbottom text\n"
	writeMemFile(t, homeWorkbuddy, original)
	homeZcode := filepath.Join(f.home, ".zcode", "AGENTS.md")
	writeMemFile(t, homeZcode, "# ZCode rules\n")
	legacyProfile := filepath.Join(f.legacy, "u7_memory.md")
	writeMemFile(t, legacyProfile, memoryConsoleEnvelope)

	rec := do(t, srv, "POST", "/api/console/memory/write", `{"text":"new memory","platform":"workbuddy"}`)
	if rec.Code != 200 {
		t.Fatalf("append: %d %s", rec.Code, rec.Body.String())
	}
	var result map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &result)
	if result["ok"] != true || result["mode"] != "append" || result["platform"] != "workbuddy" || result["storage"] != "markdown" ||
		result["path"] != homeWorkbuddy || result["backup"] != homeWorkbuddy+".bak" || result["chars"].(float64) != float64(len("old line\nnew memory")) ||
		result["updated_at"] == "" {
		t.Fatalf("append result = %#v", result)
	}
	wantAppended := "Top\n\n## 记忆（网关维护）\n\nold line\nnew memory\n\n## Bottom\nbottom text\n"
	if raw, _ := os.ReadFile(homeWorkbuddy); string(raw) != wantAppended {
		t.Fatalf("after append = %q, want %q", raw, wantAppended)
	}
	if backup, _ := os.ReadFile(homeWorkbuddy + ".bak"); string(backup) != original {
		t.Fatalf("backup = %q", backup)
	}

	rec = do(t, srv, "POST", "/api/console/memory/write", `{"text":"replaced body","mode":"replace","platform":"workbuddy"}`)
	if rec.Code != 200 {
		t.Fatalf("replace: %d %s", rec.Code, rec.Body.String())
	}
	var replaced map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &replaced)
	if replaced["mode"] != "replace" || replaced["storage"] != "markdown" || replaced["chars"].(float64) != float64(len("replaced body")) {
		t.Fatalf("replace result = %#v", replaced)
	}
	if got := memory.ReadBlock(homeWorkbuddy, ""); got != "replaced body" {
		t.Fatalf("block after replace = %q", got)
	}
	if raw, _ := os.ReadFile(homeWorkbuddy); !strings.Contains(string(raw), "## Bottom\nbottom text\n") || !strings.HasPrefix(string(raw), "Top\n\n## 记忆（网关维护）\n\nreplaced body\n") {
		t.Fatalf("replace must keep the client's text: %q", raw)
	}

	// ZCode has no gateway block yet: the append writes the first one after
	// the client's own Markdown.
	rec = do(t, srv, "POST", "/api/console/memory/write", `{"text":"zcode note","platform":"zcode"}`)
	if rec.Code != 200 {
		t.Fatalf("zcode write: %d %s", rec.Code, rec.Body.String())
	}
	var zc map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &zc)
	if zc["platform"] != "zcode" || zc["storage"] != "markdown" || zc["mode"] != "append" || zc["chars"].(float64) != 10 {
		t.Fatalf("zcode result = %#v", zc)
	}
	wantZcode := "# ZCode rules\n\n## 记忆（网关维护）\n\nzcode note\n"
	if raw, _ := os.ReadFile(homeZcode); string(raw) != wantZcode {
		t.Fatalf("zcode file = %q, want %q", raw, wantZcode)
	}

	// No WorkBuddy profile under this home: the CLI store's envelope answers
	// and is rewritten whole, uid taken from the file name.
	t.Setenv("APIHUB_CLIENT_HOME", f.home2)
	rec = do(t, srv, "POST", "/api/console/memory/write", `{"text":"cli memory","platform":"workbuddy","uid":"u7"}`)
	if rec.Code != 200 {
		t.Fatalf("profile write: %d %s", rec.Code, rec.Body.String())
	}
	var profile map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &profile)
	wantBody := "old env block\ncli memory"
	if profile["ok"] != true || profile["storage"] != "profile" || profile["platform"] != "workbuddy" || profile["mode"] != "append" ||
		profile["path"] != legacyProfile || profile["chars"].(float64) != float64(len(wantBody)) {
		t.Fatalf("profile result = %#v", profile)
	}
	if got := memory.ReadBlock(legacyProfile, ""); got != wantBody {
		t.Fatalf("profile block = %q, want %q", got, wantBody)
	}
	if raw, _ := os.ReadFile(legacyProfile); !strings.HasPrefix(string(raw), "# User Memory Profile\n> Last updated: ") || !strings.Contains(string(raw), "\"uid\": \"u7\"") {
		t.Fatalf("envelope shape = %q", raw)
	}
	// Replace without uid picks the newest CLI profile and swaps the body.
	rec = do(t, srv, "POST", "/api/console/memory/write", `{"text":"only new","mode":"replace","platform":"workbuddy"}`)
	if rec.Code != 200 {
		t.Fatalf("profile replace: %d %s", rec.Code, rec.Body.String())
	}
	if got := memory.ReadBlock(legacyProfile, ""); got != "only new" {
		t.Fatalf("profile replace block = %q", got)
	}

	// Refusals keep the legacy wording.
	cases := []struct {
		body   string
		status int
		detail string
	}{
		{`not json`, 400, "请求体必须是 JSON"},
		{`{"text":"   ","platform":"workbuddy"}`, 400, "记忆内容不能为空"},
		{`{"text":"x","mode":"bogus"}`, 400, "mode 只能是 append 或 replace"},
		{`{"text":"x","platform":"grok"}`, 404, "未找到 grok 的记忆文件（先在客户端登录一次，或该客户端无文件式记忆）"},
	}
	for _, tc := range cases {
		rec = do(t, srv, "POST", "/api/console/memory/write", tc.body)
		if rec.Code != tc.status || detailOf(t, rec) != tc.detail {
			t.Errorf("body %s: %d %q, want %d %q", tc.body, rec.Code, detailOf(t, rec), tc.status, tc.detail)
		}
	}
	// Nothing to write to: the empty platform falls back to WorkBuddy's label.
	t.Setenv("APIHUB_MEMORY_ROOT", filepath.Join(f.root, "nolegacy"))
	rec = do(t, srv, "POST", "/api/console/memory/write", `{"text":"x"}`)
	if rec.Code != 404 || detailOf(t, rec) != "未找到 WorkBuddy 的记忆文件（先在客户端登录一次，或该客户端无文件式记忆）" {
		t.Fatalf("no target: %d %s", rec.Code, rec.Body.String())
	}
	if code := nonLoopback(t, srv, "POST", "/api/console/memory/write", `{"text":"x"}`); code != 403 {
		t.Fatalf("non-loopback = %d", code)
	}
}
