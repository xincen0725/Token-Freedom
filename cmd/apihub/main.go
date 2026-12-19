// apihub is the Token-Freedom gateway skeleton (P1): a config-driven
// HTTP server exposing /health and /v1/models from the frozen contract,
// the debug-only /debug/echo SSE path, and the loopback-only runtime
// settings endpoint backed by the switch document.
package main

import (
	"log"
	"net/http"
	"os"

	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
	"github.com/xincen0725/token-freedom/internal/httpd"
)

func main() {
	port := os.Getenv("TF_PORT")
	if port == "" {
		port = "8890"
	}
	modelsDir := os.Getenv("TF_MODELS_DIR")
	if modelsDir == "" {
		modelsDir = "fixtures/catalog"
	}
	settingsFile := os.Getenv("TF_SETTINGS_FILE")

	srv := &httpd.Server{Config: httpd.Config{ModelsDir: modelsDir, SettingsFile: settingsFile}}
	if settingsFile != "" {
		srv.Settings = runtimesettings.New(settingsFile)
	}
	addr := ":" + port
	log.Printf("apihub listening on %s (models_dir=%s settings=%s)", addr, modelsDir, settingsFile)
	if err := http.ListenAndServe(addr, srv.Handler()); err != nil {
		log.Fatalf("listen %s: %v", addr, err)
	}
}
