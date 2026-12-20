// Package service is the P4-c service layer: one registry of provider
// clients built from the *new* gateway's own config, and the direct
// forwarding path that resolves a canonical request to exactly one sidecar
// client and streams the reply. It never touches the legacy gateway.
package service

import (
	"errors"
	"sync"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	coreprotocol "github.com/xincen0725/token-freedom/internal/core/protocol"
	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/core/render"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
	"github.com/xincen0725/token-freedom/internal/sidecar"
)

// Registry holds one Sidecar per configured provider, resolved from the
// provider list the operators file declares.
type Registry struct {
	mu       sync.RWMutex
	Config   []providers.ProviderConfig
	Clients  map[string]*sidecar.Client
	Settings *runtimesettings.Settings
	StateDir string
}

// ErrNoRoute is the resolution failure when no enabled provider's
// allow-list matches the model — the legacy "model nothing serves".
var ErrNoRoute = errors.New("no provider serves this model")

// NewRegistry builds the record; Start wires the sidecar clients once
// the config is loaded.
func NewRegistry(config []providers.ProviderConfig, settings *runtimesettings.Settings, stateDir string) *Registry {
	return &Registry{Config: config, Clients: map[string]*sidecar.Client{}, Settings: settings, StateDir: stateDir}
}

// Start materialises a sidecar client per enabled provider. Keys come from
// EnvAPIKeys (api_key_env indirection resolved here), the settings source
// re-reads each request so console flips are effective next request.
func (r *Registry) Start() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, provider := range r.Config {
		if !provider.Enabled {
			continue
		}
		keys := provider.EnvAPIKeys()
		if len(keys) == 0 || keys[0] == "" {
			continue
		}
		cfg := sidecar.Config{
			ID:             provider.ID,
			Platform:       provider.Platform,
			BaseURL:        provider.BaseURL,
			TimeoutSeconds: time.Duration(provider.TimeoutSeconds * float64(time.Second)),
			MaxRPM:         provider.MaxRPM,
			Origin:         "config",
			HealthPath:     provider.HealthPath,
			Models:         provider.Models,
		}
		client := sidecar.New(cfg, keys, &sidecar.HTTPTransport{
			Timeout: cfg.TimeoutSeconds,
		}, nil, r.statePath(provider.ID))
		if r.Settings != nil {
			source := func() sidecar.RuntimeSettings {
				compressEnabled, compressMode, triggerPercent, toolsNameCase := r.Settings.Sidecar()
				return sidecar.RuntimeSettings{
					CompressEnabled: compressEnabled,
					CompressMode:    compressMode,
					CompressTrigger: triggerPercent,
					ToolsNameCase:   toolsNameCase,
				}
			}
			client.SettingsSource = source
		}
		r.Clients[provider.ID] = client
	}
}

func (r *Registry) statePath(id string) string {
	if r.StateDir == "" {
		return ""
	}
	return r.StateDir + "/" + id + ".state.json"
}

// Resolve finds the enabled provider whose allow-list matches the model
// and returns that provider's client. Second source of truth vs the config
// scan, exercised per request.
func (r *Registry) Resolve(model string) (*providers.ProviderConfig, *sidecar.Client) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for index := range r.Config {
		provider := r.Config[index]
		if !provider.Enabled || !provider.MatchesModel(model) {
			continue
		}
		client, ok := r.Clients[provider.ID]
		if !ok {
			return &provider, nil
		}
		return &provider, client
	}
	return nil, nil
}

// Forward parses the request (same canonical parse as the passthrough
// shell), resolves the provider, streams the canonical events through the
// sidecar client, and renders chat.completions SSE frames. It returns:
//
//	status = 0        — response already written to out.
//	err == nil        — stream completed and closed.
//	status + err      — the typed HTTP failure to surface.
func (r *Registry) Forward(
	parsed contracts.CanonicalRequest,
	model string,
	out func(string) error,
) (int, error) {
	_, client := r.Resolve(model)
	if client == nil {
		return 0, ErrNoRoute
	}
	writer := render.NewChatStreamWriter(model)
	if err := out(joinFrames(writer.Frames())); err != nil {
		return 0, err
	}
	emit := func(event contracts.CanonicalEvent) error {
		frames := writer.Feed(event, model)
		return out(joinFrames(frames))
	}
	upstreamErr := client.Stream(parsed, emit)
	if upstreamErr != nil {
		return upstreamErr.Status, upstreamErr
	}
	// Close once: the sidecar's event stream already delivered done; the
	// writer closes the tail the same as buffered.
	return 0, out(joinFrames(writer.Close(model)))
}

func joinFrames(frames []string) string {
	out := ""
	for _, frame := range frames {
		out += frame
	}
	return out
}

// ParseChat de-duplicates the shell's canonical parse: json-in, canonical
// request-out so the two entry paths cannot drift.
func ParseChat(data map[string]any, headers map[string]string) (contracts.CanonicalRequest, error) {
	return coreprotocol.ParseChatRequest(data, coreprotocol.SessionKeyFromHeaders(headers))
}
