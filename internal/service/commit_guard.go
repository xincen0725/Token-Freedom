package service

import (
	"log"
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/providers"
)

// logCommitGuardFollowUp mirrors the legacy warning:
//
//	commit guard: %s/%s ended text-only with a forward commitment (%r...);
//	re-issuing once with a nudge
//
// The text is trimmed and cut to the first 80 runes like the legacy
// empty_text.strip()[:80].
func logCommitGuardFollowUp(provider *providers.ProviderConfig, model, text string) {
	platform := ""
	if provider != nil {
		platform = provider.Platform
	}
	preview := strings.TrimSpace(text)
	if runes := []rune(preview); len(runes) > 80 {
		preview = string(runes[:80])
	}
	log.Printf("commit guard: %s/%s ended text-only with a forward commitment (%q...); re-issuing once with a nudge",
		platform, model, preview)
}
