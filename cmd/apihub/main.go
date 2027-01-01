// apihub is the Token-Freedom gateway skeleton: a config-driven HTTP server
// exposing /health, /v1/models, the debug-only /debug/echo SSE path, the
// loopback-only runtime settings endpoint, the P3 console page, and — with
// TF_LEGACY_BASE set — the P4-a passthrough shell for /v1/chat/completions.
package main

import (
	"bytes"
	"context"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/egress"
	"github.com/xincen0725/token-freedom/internal/core/logbuffer"
	providerscore "github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
	"github.com/xincen0725/token-freedom/internal/httpd"
	"github.com/xincen0725/token-freedom/internal/service"
	"github.com/xincen0725/token-freedom/internal/web/assembly"
)

// legacyTransport is the P4-a passthrough carrier: one buffered round trip
// to the still-running legacy gateway, echoing its exact answer.
type legacyTransport struct {
	base    string
	timeout time.Duration
}

func (t *legacyTransport) Do(method, url string, headers map[string]string, body []byte) (*httpd.Response, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		return nil, err
	}
	for name, value := range headers {
		if value == "" {
			continue
		}
		req.Header.Set(name, value)
	}
	client := &http.Client{Timeout: t.timeout}
	raw, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer raw.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(raw.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	flat := map[string]string{}
	for name, values := range raw.Header {
		if len(values) > 0 {
			flat[http.CanonicalHeaderKey(name)] = values[0]
		}
	}
	return &httpd.Response{StatusCode: raw.StatusCode, Headers: flat, Body: payload}, nil
}

func main() {
	logRing := logbuffer.NewRing(logbuffer.DefaultCapacity)
	log.SetOutput(io.MultiWriter(os.Stderr, logbuffer.LogWriter{Ring: logRing, Name: "apihub"}))
	port := os.Getenv("TF_PORT")
	if port == "" {
		port = "8890"
	}
	modelsDir := os.Getenv("TF_MODELS_DIR")
	if modelsDir == "" {
		modelsDir = "fixtures/catalog"
	}
	settingsFile := os.Getenv("TF_SETTINGS_FILE")
	webDir := os.Getenv("TF_WEB_DIR")
	if webDir == "" {
		webDir = "web"
	}
	legacyBase := os.Getenv("TF_LEGACY_BASE")
	backend := os.Getenv("TF_BACKEND")
	providersFile := os.Getenv("TF_PROVIDERS_FILE")
	stateDir := os.Getenv("TF_STATE_DIR")
	apiKeys := []string{}
	if raw := os.Getenv("TF_API_KEYS"); raw != "" {
		for _, key := range strings.Split(raw, ",") {
			if trimmed := strings.TrimSpace(key); trimmed != "" {
				apiKeys = append(apiKeys, trimmed)
			}
		}
	}

	srv := &httpd.Server{Config: httpd.Config{
		ModelsDir: modelsDir, SettingsFile: settingsFile, WebDir: webDir,
		LegacyBase: legacyBase, APIKeys: apiKeys,
		ProvidersFile: providersFile, Backend: backend, StateDir: stateDir,
	}, Logs: logRing}
	if settingsFile != "" {
		srv.Settings = runtimesettings.New(settingsFile)
	}
	if webDir != "" {
		srv.Console = consoleweb.New(webDir)
	}
	if legacyBase != "" {
		// Buffered passthrough: the legacy gateway stays the production
		// truth; this shell only validates and mirrors. 90 s matches the
		// longest legacy model turn before it streams its first frame.
		srv.Legacy = &legacyTransport{base: legacyBase, timeout: 90 * time.Second}
	}
	if backend == "go" && providersFile != "" {
		providers, err := providerscore.LoadProviders(providersFile)
		if err != nil {
			log.Fatalf("load providers %s: %v", providersFile, err)
		}
		// The process-wide exit pool: the providers file's [[egress]] tables
		// first, then the runtime slots under the state dir (legacy app.py:
		// config slots, then egress_slots.json). A malformed [[egress]] table
		// stops startup, as legacy ConfigError did.
		slotsPath := ""
		if stateDir != "" {
			slotsPath = filepath.Join(stateDir, "egress_slots.json")
		}
		exitPool, warnings, poolErr := egress.BuildPool(providersFile, slotsPath)
		if poolErr != nil {
			log.Fatalf("load egress from %s: %v", providersFile, poolErr)
		}
		for _, warning := range warnings {
			log.Printf("egress: %s", warning)
		}
		service.GrokEgress = exitPool
		srv.Registry = service.NewRegistry(providers, srv.Settings, stateDir)
		srv.Registry.Start()
		log.Printf("direct mode: %d providers loaded from %s", len(srv.Registry.Clients), providersFile)
		for _, provider := range srv.Registry.Config {
			if provider.Kind == "workbuddy-native" {
				srv.Registry.StartWorkbuddyActivity(context.Background(), provider.ID)
			}
		}
	}
	addr := ":" + port
	log.Printf("apihub listening on %s (models_dir=%s settings=%s web=%s legacy=%s backend=%s)",
		addr, modelsDir, settingsFile, webDir, legacyBase, backend)
	if err := http.ListenAndServe(addr, srv.Handler()); err != nil {
		log.Fatalf("listen %s: %v", addr, err)
	}
}
