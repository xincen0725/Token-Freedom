package classify

import "strings"

// grokModerationMarkers are the phrases xAI uses when its content
// moderation refuses a prompt. The HTTP status is 403 with a
// permission-denied code, identical to an entitlement refusal, so the
// message text is the only thing that separates "this prompt is blocked
// on every account" from "this token is dead".
var grokModerationMarkers = []string{
	"can't help with that request",
	"can\u2019t help with that request",
	"cannot help with that request",
	"against my content policy",
	"content policy",
	"content moderation",
}

func grokIsContentModeration(body any) bool {
	message := strings.ToLower(ExtractMessage(body))
	if message == "" {
		return false
	}
	for _, marker := range grokModerationMarkers {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}
