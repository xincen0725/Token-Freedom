package httpd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
	"github.com/xincen0725/token-freedom/internal/web/assembly"
)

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

func newSettingsServer(t *testing.T) (*Server, *runtimesettings.Settings) {
	t.Helper()
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	srv := &Server{
		Config:   Config{ModelsDir: filepath.Join(t.TempDir(), "catalog")},
		Settings: settings,
	}
	return srv, settings
}

// do runs one request through the assembled handler with a loopback peer.
func do(t *testing.T, srv *Server, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req.RemoteAddr = "127.0.0.1:12345"
	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, req)
	return recorder
}

func TestRuntimeViewServesDefaults(t *testing.T) {
	srv, _ := newSettingsServer(t)
	recorder := do(t, srv, "GET", "/api/console/settings/runtime", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	var payload struct {
		OK      bool           `json:"ok"`
		Runtime map[string]any `json:"runtime"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !payload.OK {
		t.Fatal("ok missing")
	}
	if payload.Runtime["context_compress_mode"] != "summary" {
		t.Fatalf("default mode = %v", payload.Runtime["context_compress_mode"])
	}
	if payload.Runtime["tools_name_case"] != "client" {
		t.Fatalf("default case = %v", payload.Runtime["tools_name_case"])
	}
	if payload.Runtime["context_compress_enabled"] != false {
		t.Fatalf("default enabled = %v", payload.Runtime["context_compress_enabled"])
	}
}

func TestRuntimeUpdateBodyThenQueryWins(t *testing.T) {
	srv, settings := newSettingsServer(t)
	body := `{"context_compress_enabled":true,"tools_name_case":"lower","unknown_key":"ignored"}`
	recorder := do(t, srv, "POST", "/api/console/settings/runtime", body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	if !settings.Snapshot().CompressEnabled || settings.Snapshot().ToolsNameCase != "lower" {
		t.Fatalf("body update not applied: %+v", settings.Snapshot())
	}

	// Query spelling wins over a JSON body that says otherwise.
	recorder = do(t, srv, "POST",
		"/api/console/settings/runtime?context_compress_mode=truncate",
		`{"context_compress_mode":"summary"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	if settings.Snapshot().CompressMode != "truncate" {
		t.Fatalf("query should win: %+v", settings.Snapshot())
	}
}

func TestRuntimeBadValuesClampNotPollute(t *testing.T) {
	srv, settings := newSettingsServer(t)
	recorder := do(t, srv, "POST",
		"/api/console/settings/runtime?context_compress_trigger_percent=400&tools_name_case=MIXED",
		"")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	snapshot := settings.Snapshot()
	if snapshot.CompressTrigger != 100 {
		t.Fatalf("percent = %d, want clamped 100", snapshot.CompressTrigger)
	}
	if snapshot.ToolsNameCase != "client" {
		t.Fatalf("case = %q, want untouched client", snapshot.ToolsNameCase)
	}
}

func TestRuntimeGuardRejectsNonLoopback(t *testing.T) {
	srv, _ := newSettingsServer(t)
	req := httptest.NewRequest("GET", "/api/console/settings/runtime", nil)
	req.RemoteAddr = "203.0.113.7:9999"
	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", recorder.Code)
	}
}

func TestRuntimeUninitialisedIs503(t *testing.T) {
	srv := &Server{Config: Config{ModelsDir: ""}}
	req := httptest.NewRequest("GET", "/api/console/settings/runtime", nil)
	req.RemoteAddr = "127.0.0.1:1"
	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", recorder.Code)
	}
}

// -- /console ---------------------------------------------------------------

func consoleServer(t *testing.T, webDir string) *Server {
	t.Helper()
	return &Server{
		Config: Config{
			ModelsDir: filepath.Join(t.TempDir(), "catalog"),
			WebDir:    webDir,
		},
		Console: consoleweb.New(webDir),
	}
}

func TestConsoleRouteIsLoopbackOnly(t *testing.T) {
	root := repoRoot(t)
	srv := consoleServer(t, filepath.Join(root, "web"))
	req := httptest.NewRequest("GET", "/console", nil)
	req.RemoteAddr = "203.0.113.9:42"
	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", recorder.Code)
	}
}

func TestConsoleRouteServesTheAssembledPage(t *testing.T) {
	root := repoRoot(t)
	srv := consoleServer(t, filepath.Join(root, "web"))
	req := httptest.NewRequest("GET", "/console", nil)
	req.RemoteAddr = "127.0.0.1:7777"
	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	page := recorder.Body.String()
	if !strings.HasPrefix(page, "<!DOCTYPE html>") {
		t.Fatalf("page does not start with DOCTYPE: %.60q", page)
	}
	if !strings.Contains(page, "<title>APIHUB 控制台</title>") {
		t.Fatal("title missing")
	}
	if !strings.Contains(page, "renderSidebar()") {
		t.Fatal("script content missing")
	}
	if !strings.HasSuffix(page, "</html>\r\n") {
		t.Fatal("page does not end with the legacy CRLF footer")
	}
	// The route must serve exactly the assembled page: byte length is the
	// cheapest whole-page check, and the differential test owns SHA256.
	want, err := srv.Console.Page()
	if err != nil {
		t.Fatalf("assembler page: %v", err)
	}
	if len(page) != len(want) || page != want {
		t.Fatalf("served page differs from assembled page: served=%d assembled=%d", len(page), len(want))
	}
}

func TestConsoleMissingBlocksIs503(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "none")
	_ = os.MkdirAll(empty, 0o755)
	srv := consoleServer(t, empty)
	req := httptest.NewRequest("GET", "/console", nil)
	req.RemoteAddr = "127.0.0.1:1"
	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", recorder.Code)
	}
}

// The console runtime endpoint carries the operator prompt too: body and
// query merge, query wins, and the view echoes both keys.
func TestRuntimePromptRoundTripThroughHTTP(t *testing.T) {
	srv, settings := newSettingsServer(t)
	recorder := do(t, srv, "POST", "/api/console/settings/runtime",
		`{"system_prompt":"运营提示","prompt_mode":"append"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	if prompt, mode := settings.Prompt(); prompt != "运营提示" || mode != "append" {
		t.Fatalf("settings = %q / %q", prompt, mode)
	}
	// Query spelling wins over the JSON body.
	recorder = do(t, srv, "POST", "/api/console/settings/runtime?prompt_mode=replace",
		`{"prompt_mode":"append"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	if _, mode := settings.Prompt(); mode != "replace" {
		t.Fatalf("query did not win: %q", mode)
	}
	recorder = do(t, srv, "GET", "/api/console/settings/runtime", "")
	var payload struct {
		Runtime map[string]any `json:"runtime"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if payload.Runtime["system_prompt"] != "运营提示" || payload.Runtime["prompt_mode"] != "replace" {
		t.Fatalf("view = %v", payload.Runtime)
	}
}
