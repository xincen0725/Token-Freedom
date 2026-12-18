// apihub is the Token-Freedom gateway skeleton (P1): a config-driven
// HTTP server exposing /health and /v1/models from the frozen contract
// plus the debug-only /debug/echo SSE path.
package main

import (
	"log"
	"net/http"
	"os"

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

	srv := &httpd.Server{Config: httpd.Config{ModelsDir: modelsDir}}
	addr := ":" + port
	log.Printf("apihub listening on %s (models_dir=%s)", addr, modelsDir)
	if err := http.ListenAndServe(addr, srv.Handler()); err != nil {
		log.Fatalf("listen %s: %v", addr, err)
	}
}
