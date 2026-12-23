// Package workbuddy — P8 capture-block slice: the opt-in 11-128 dump
// (legacy providers/workbuddy_native.py _capture_block lines 3330-3388 and
// capture_dir lines 642-645).
//
// The 11-128 verdict depends on the exact bytes of the system prompt and
// tool declarations, so a log line ("blocked") cannot tell which segment
// tripped it. The dump keeps everything needed to bisect offline; the
// Authorization header is replaced before writing, and only the newest
// CaptureKeep files are kept. Off unless APIHUB_WORKBUDDY_CAPTURE says so.
package workbuddy

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// CaptureEnv is the operator opt-in environment variable.
const CaptureEnv = "APIHUB_WORKBUDDY_CAPTURE"

// CaptureKeep is how many dump files survive a write.
const CaptureKeep = 50

// CaptureDir is where opt-in 11-128 dumps land:
// accounts_dir().parent.parent / "logs" / "workbuddy-capture"
// (data/workbuddy/accounts -> data/logs/workbuddy-capture).
func CaptureDir(accountsDir string) string {
	cleaned := filepath.Clean(accountsDir)
	return filepath.Join(filepath.Dir(filepath.Dir(cleaned)), "logs", "workbuddy-capture")
}

// CaptureEnabled reports whether the operator opted in: the env value,
// trimmed and lower-cased, must be one of 1 / true / yes / on.
func CaptureEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(CaptureEnv))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// CaptureInput is one channel rejection to dump.
type CaptureInput struct {
	ProviderID   string
	Account      *AccountFields
	Model        string
	Body         map[string]any
	Headers      map[string]string
	Status       int
	ResponseText string
	Stage        string
	// AccountsDir overrides the store lookup (tests); "" reads AccountsDir().
	AccountsDir string
	// Now is the dump clock; zero reads time.Now().
	Now time.Time
}

func firstRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}

// CaptureBlock writes one channel-check rejection dump when the operator
// opted in. It returns the written path ("" when disabled or on a write
// failure) and the error, the way the legacy method logs instead of
// raising: a full disk must never turn a channel rejection into a crash.
func CaptureBlock(in CaptureInput) (string, error) {
	if !CaptureEnabled() {
		return "", nil
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	accountsDir := in.AccountsDir
	if accountsDir == "" {
		accountsDir = AccountsDir()
	}
	root := CaptureDir(accountsDir)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	stage := in.Stage
	if stage == "" {
		stage = "original"
	}
	stamp := now.Format("20060102-150405-000000")
	path := filepath.Join(root, stamp+"-"+stage+".json")

	redacted := map[string]string{}
	for name, value := range in.Headers {
		redacted[name] = value
	}
	redacted["Authorization"] = "Bearer ***"

	accountUID := ""
	domain := ""
	if in.Account != nil {
		accountUID = in.Account.UID
		domain = in.Account.Domain
	}
	payload := map[string]any{
		"captured_at":     now.Format(time.RFC3339Nano),
		"provider":        in.ProviderID,
		"account":         accountUID,
		"domain":          domain,
		"model":           in.Model,
		"stage":           stage,
		"status":          in.Status,
		"response":        firstRunes(in.ResponseText, 4000),
		"request_headers": redacted,
		"request_body":    in.Body,
	}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(payload); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, bytes.TrimRight(buffer.Bytes(), "\n"), 0o644); err != nil {
		return "", err
	}
	pruneCaptureDir(root)
	return path, nil
}

// pruneCaptureDir keeps only the newest CaptureKeep *.json files, sorted by
// name (the timestamp prefix makes name order time order). Removal errors
// are ignored, as in the legacy loop.
func pruneCaptureDir(root string) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	names := []string{}
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	if len(names) <= CaptureKeep {
		return
	}
	for _, name := range names[:len(names)-CaptureKeep] {
		_ = os.Remove(filepath.Join(root, name))
	}
}

// captureBlock is the StreamOnce wiring: legacy calls _capture_block with
// the account, request, built body, sent headers, status, response text and
// stage, and ignores write trouble.
func captureBlock(providerID string, account *AccountFields, request contracts.CanonicalRequest, body map[string]any, headers map[string]string, status int, responseText, stage string) {
	if !CaptureEnabled() {
		return
	}
	_, _ = CaptureBlock(CaptureInput{
		ProviderID:   providerID,
		Account:      account,
		Model:        request.Model,
		Body:         body,
		Headers:      headers,
		Status:       status,
		ResponseText: responseText,
		Stage:        stage,
	})
}
