package service

import (
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/inject"
	"github.com/xincen0725/token-freedom/internal/core/memory"
	"github.com/xincen0725/token-freedom/internal/core/providers"
)

type memoryBlock struct {
	platforms []string
	body      string
}

func containsPlatform(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

// memoryBlocks mirrors legacy routes._memory_blocks: one block per
// memory-capable platform the operator selected (empty scope = every capable
// platform), each scoped to exactly that platform and carrying its own paths;
// plus one neutral block for the given external platforms (unknown client, no
// paths named), filtered by the same selection: a selected list that names no
// external platform sends them nothing, as the selection asked.
func memoryBlocks(enabled bool, chosen []string, systemMemory string, externalPlatforms []string, now time.Time) []memoryBlock {
	if !enabled {
		return nil
	}
	blocks := []memoryBlock{}
	fallback := memory.FallbackPaths(now)
	for _, platform := range memory.MemoryPlatforms {
		if len(chosen) > 0 && !containsPlatform(chosen, platform) {
			continue
		}
		paths := memory.MemoryPaths(platform, systemMemory, now)
		blocks = append(blocks, memoryBlock{
			platforms: []string{platform},
			body:      memory.Instructions(paths, fallback, memory.ArchiveChars, 4000),
		})
	}
	if len(externalPlatforms) > 0 {
		wanted := []string{}
		for _, name := range externalPlatforms {
			if len(chosen) == 0 || containsPlatform(chosen, name) {
				wanted = append(wanted, name)
			}
		}
		if len(wanted) > 0 {
			blocks = append(blocks, memoryBlock{
				platforms: wanted,
				body:      memory.NeutralInstructions(4000),
			})
		}
	}
	return blocks
}

func memoryBlockApplies(block memoryBlock, platform string) bool {
	if strings.TrimSpace(block.body) == "" {
		return false
	}
	if len(block.platforms) == 0 {
		return true
	}
	return containsPlatform(block.platforms, platform)
}

// systemText mirrors legacy _system_text: non-blank system rows joined in order
// with blank lines.
func systemText(messages []contracts.Message) string {
	parts := []string{}
	for _, message := range messages {
		if message.Role != contracts.RoleSystem {
			continue
		}
		if text := message.Text(); strings.TrimSpace(text) != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n\n")
}

// replaceSystem collapses every system row into one at the front (legacy
// _replace_system): a second system row is what upstreams reject.
func replaceSystem(request contracts.CanonicalRequest, text string) contracts.CanonicalRequest {
	rest := make([]contracts.Message, 0, len(request.Messages)+1)
	if strings.TrimSpace(text) != "" {
		content := text
		rest = append(rest, contracts.Message{Role: contracts.RoleSystem, Content: &content})
	}
	for _, message := range request.Messages {
		if message.Role == contracts.RoleSystem {
			continue
		}
		rest = append(rest, message)
	}
	request.Messages = rest
	return request
}

// providerIsExternal reports whether the provider is a sidecar (console-owned)
// route rather than one of the native platforms. External routes carry no
// recognised client platform, so they get the neutral memory block.
func providerIsExternal(provider *providers.ProviderConfig) bool {
	if provider == nil {
		return false
	}
	switch provider.Kind {
	case "zcode-native", "qoder-native", "vibe-native", "codearts-native", "grok-native", "workbuddy-native":
		return false
	}
	return true
}

// applyMemoryPrompt is superseded by applyInjection below (kept for callers/tests).
// memory_prompt_enabled is on, append the selected platform's memory
// maintenance block to the system prompt (suffix slot, never a second system
// row), idempotently. The operator-block store (injection.json) and
// before_user/after_user slots are not ported; memory blocks only use suffix.
func (r *Registry) applyMemoryPrompt(request contracts.CanonicalRequest, platform string, external bool) contracts.CanonicalRequest {
	if r == nil || r.Settings == nil {
		return request
	}
	enabled, chosen, systemMemory := r.Settings.MemoryPromptPolicy()
	if !enabled {
		return request
	}
	externalPlatforms := []string{}
	if external && platform != "" {
		externalPlatforms = []string{platform}
	}
	blocks := memoryBlocks(enabled, chosen, systemMemory, externalPlatforms, time.Now())
	if len(blocks) == 0 {
		return request
	}

	original := systemText(request.Messages)
	existing := strings.TrimSpace(original)
	seen := []string{existing}
	suffix := []string{}
	for _, block := range blocks {
		if !memoryBlockApplies(block, platform) {
			continue
		}
		body := strings.TrimSpace(block.body)
		if body == "" {
			continue
		}
		already := false
		for _, text := range seen {
			if strings.Contains(text, body) {
				already = true
				break
			}
		}
		if already {
			continue
		}
		seen = append(seen, body)
		suffix = append(suffix, body)
	}
	// Legacy inject.merge: _join([prefix, existing.strip(), suffix], "\n\n").
	parts := []string{}
	if existing != "" {
		parts = append(parts, existing)
	}
	if joinedSuffix := strings.Join(suffix, "\n\n"); strings.TrimSpace(joinedSuffix) != "" {
		parts = append(parts, strings.TrimSpace(joinedSuffix))
	}
	merged := strings.Join(parts, "\n\n")
	if merged == original {
		return request
	}
	return replaceSystem(request, merged)
}

// applyInjection ports legacy routes._apply_injection verbatim: operator
// blocks from InjectionStore PLUS built-in memory blocks (when
// memory_prompt_enabled), merged in one pass via inject.Merge + WrapFirstUser
// (prefix/suffix on system text, before_user/after_user on the first user
// message) so operator text and memory blocks compose identically.
func (r *Registry) applyInjection(request contracts.CanonicalRequest, platform string, external bool, externalPlatforms []string, blocks []inject.Block, keyID string) contracts.CanonicalRequest {
	all := append([]inject.Block{}, blocks...)
	if r != nil && r.Settings != nil {
		enabled, chosen, systemFile := r.Settings.MemoryPromptPolicy()
		if enabled {
			for _, block := range memoryBlockValues(true, chosen, systemFile, externalPlatforms, platform, external, time.Now()) {
				all = append(all, block)
			}
		}
	}
	if len(all) == 0 {
		return request
	}
	original := systemText(request.Messages)
	merged := inject.Merge(original, all, platform, keyID)
	if merged != original {
		request = replaceSystem(request, merged)
	}
	messages, _ := inject.WrapFirstUser(request.Messages, all, platform, keyID)
	request.Messages = messages
	return request
}

func memoryBlockValues(enabled bool, chosen []string, systemMemory string, externalPlatforms []string, currentPlatform string, currentExternal bool, now time.Time) []inject.Block {
	blocks := []inject.Block{}
	if externalPlatforms == nil && currentExternal && currentPlatform != "" {
		externalPlatforms = []string{currentPlatform}
	}
	fallback := memory.FallbackPaths(now)
	for _, platform := range memory.MemoryPlatforms {
		if len(chosen) > 0 && !containsPlatform(chosen, platform) {
			continue
		}
		paths := memory.MemoryPaths(platform, systemMemory, now)
		b, err := inject.MakeBlock("builtin-memory:"+platform, "记忆维护", memory.Instructions(paths, fallback, memory.ArchiveChars, 4000), inject.SlotSuffix, true, []string{platform}, nil)
		if err == nil {
			blocks = append(blocks, b)
		}
	}
	if len(externalPlatforms) > 0 {
		wanted := []string{}
		for _, name := range externalPlatforms {
			if len(chosen) == 0 || containsPlatform(chosen, name) {
				wanted = append(wanted, name)
			}
		}
		if len(wanted) > 0 {
			b, err := inject.MakeBlock("builtin-memory:external", "记忆维护", memory.NeutralInstructions(4000), inject.SlotSuffix, true, wanted, nil)
			if err == nil {
				blocks = append(blocks, b)
			}
		}
	}
	return blocks
}

// InjectionStoreFactory returns the process-wide InjectionStore for a path
// (memoised by path so all providers of one server share one file store).
var (
	injectionStoresMu sync.Mutex
	injectionStores   = map[string]*inject.Store{}
)

// ForInjectionStore returns a cached *inject.Store for path (default when empty:
// "data/injection.json").
func ForInjectionStore(path string) *inject.Store {
	if path == "" {
		path = "data/injection.json"
	}
	injectionStoresMu.Lock()
	defer injectionStoresMu.Unlock()
	if store, ok := injectionStores[path]; ok {
		return store
	}
	store := inject.NewStore(path)
	injectionStores[path] = store
	return store
}

// InjectionStoreForTest lets tests attach a prebuilt store path (isolated).
func (r *Registry) SetInjectionPath(path string) {
	if r != nil {
		r.InjectionPath = path
	}
}

func (r *Registry) applyOperatorInjection(request contracts.CanonicalRequest, platform string, external bool, keyID string) contracts.CanonicalRequest {
	if r == nil {
		return request
	}
	defer func() { _ = recover() }()
	path := r.InjectionPath
	if path == "" {
		path = r.StateDir + string(filepath.Separator) + "injection.json"
		if r.StateDir == "" {
			path = "data/injection.json"
		}
	}
	store := ForInjectionStore(path)
	blocks := store.Blocks()
	externalPlatforms := []string{}
	if external && platform != "" {
		externalPlatforms = []string{platform}
	}
	return r.applyInjection(request, platform, external, externalPlatforms, blocks, keyID)
}
