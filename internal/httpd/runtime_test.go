package httpd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
)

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
