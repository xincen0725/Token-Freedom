// Package workbuddy — P8 model-cap slice: the reset-instant reader, the
// per-model ceiling check and the quota-wall parking ledger (legacy
// providers/workbuddy_native.py lines 2357-2558 and the _RESET_STAMP_RE /
// _reset_epoch pair).
//
// WorkBuddy's model window is not a fixed clock: the reset instant is only
// announced in the 429 that hits the wall, and only some replies carry it
// as a field. All three sources are pinned here, and the instant outlives
// a restart while a guess does not.
package workbuddy

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ResetStampRE matches the wall-clock wording the 6004 reply carries:
// “YYYY-MM-DD HH:MM:SS UTC+8“ (the date may use T).
var ResetStampRE = regexp.MustCompile(
	`(\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2})\s*UTC([+-]\d{1,2})(?::?(\d{2}))?`)

// ResetEpoch is the absolute instant a quota window reopens, or 0 when the
// body has none.
//
// Two shapes are in the wild: a numeric resetAt (present in some replies and
// absent in others for the same code) and the wall clock in the message
// text. The text form carries its own UTC offset, so it is converted as UTC
// and then shifted — reading it in the host's timezone lands hours off on
// any machine not already at UTC+8.
//
// Tolerant on purpose: an unparseable body must never break the request
// path, and a value that already passed is not a wait — it is a stale
// answer.
func ResetEpoch(raw []byte, now float64) float64 {
	text := string(raw)
	var payload any
	_ = json.Unmarshal(raw, &payload)
	if object, ok := payload.(map[string]any); ok {
		holder := object
		for _, key := range []string{"data", "error", "detail"} {
			if inner, ok := holder[key].(map[string]any); ok {
				holder = inner
				break
			}
		}
		stamp := 0.0
		for _, key := range []string{"resetAt", "reset_at"} {
			if value, exists := holder[key]; exists && value != nil {
				if parsed, ok := jsonNumber(value); ok && parsed != 0 {
					stamp = parsed
					break
				}
			}
		}
		if stamp > 1e11 { // milliseconds, as one reply shape reports it
			stamp /= 1000.0
		}
		if stamp > now {
			return stamp
		}
	}
	match := ResetStampRE.FindStringSubmatch(text)
	if match == nil {
		return 0.0
	}
	stampText, hoursText, minutesText := match[1], match[2], match[3]
	hours, err := strconv.Atoi(hoursText)
	if err != nil {
		return 0.0
	}
	offset := hours * 3600
	if minutesText != "" {
		minutes, err := strconv.Atoi(minutesText)
		if err != nil {
			return 0.0
		}
		sign := 1
		if hours < 0 {
			sign = -1
		}
		offset += minutes * 60 * sign
	}
	normalized := strings.Replace(stampText, "T", " ", 1)
	base, err := time.Parse("2006-01-02 15:04:05", normalized)
	if err != nil {
		return 0.0
	}
	epoch := float64(base.Unix()) - float64(offset)
	if epoch > now {
		return epoch
	}
	return 0.0
}

func jsonNumber(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	case json.Number:
		parsed, err := typed.Float64()
		return parsed, err == nil
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		return parsed, err == nil
	}
	return 0, false
}

// ModelExhausted reports whether this model's daily quota is used up on
// this account.
//
// The upstream reports the percentage and the reset time in every usage
// chunk, so the next request does not have to discover the ceiling with a
// 6004. An expired entry is cleared here; no background sweep needed.
func (a *AccountFields) ModelExhausted(model string, now float64) bool {
	name := BareModelName(model)
	entry, ok := a.ModelQuota[name]
	if !ok || entry == nil {
		return false
	}
	if percent, _ := jsonNumber(entry["percent"]); percent < 100 {
		return false
	}
	resetAt, _ := jsonNumber(entry["reset_at"])
	if resetAt != 0 && now >= resetAt {
		delete(a.ModelQuota, name)
		return false
	}
	return true
}

// MarkModelOK: a served turn proves this model's window is open, so a
// stale cap is dropped.
//
// Without this, a cap recorded from a reply that named the wrong instant
// (or a window the upstream reopened early) would keep the account's model
// out of rotation until its timestamp passed, even though the upstream was
// answering all along.
func (a *AccountFields) MarkModelOK(model string, stateDir string) {
	name := BareModelName(model)
	if name == "" {
		return
	}
	if _, present := a.ModelQuota[name]; !present {
		return
	}
	delete(a.ModelQuota, name)
	if stateDir != "" {
		_ = ClearModelCap(stateDir, a.UID, name)
	}
}

// FailureDecisionView is the slice of a classified failure this ledger
// reads: the kernel's next move, not the whole body.
type FailureDecisionView struct {
	Action          string
	Code            string
	PlatformCode    string
	CooldownSeconds int
}

// NoteFailure remembers what the upstream said about this account.
//
// The credential usually stays valid; the account is simply unusable for a
// while (rate window, model ceiling, 5xx). Only a ban or an expired
// credential disables it outright, and both are decisions the classifier
// already made — this method never invents one.
//
// stateDir is the accounts directory whose sibling state.json is written;
// "" disables persistence (in-memory only, for tests).
func (a *AccountFields) NoteFailure(decision FailureDecisionView, message, model string, retryAfter, resetAt, now float64, stateDir string) {
	a.LastError = clip(message, 200)
	switch decision.Action {
	case "ban_account":
		reason := clip(message, 120)
		a.DisabledReason = "banned: " + reason
		if stateDir != "" {
			_ = SetBan(stateDir, a.UID, reason)
		}
		return
	case "disable_account":
		a.DisabledReason = "auth: " + clip(message, 120)
		return
	}
	cooldown := decision.CooldownSeconds
	modelWall := false
	name := ""
	if decision.Action == "quota_reset" {
		// The usage block already told us this model's ceiling and reset
		// time; a 6004 only confirms it. Prefer the upstream's reset over a
		// guessed local midnight.
		name = BareModelName(model)
		if name != "" {
			if a.ModelQuota == nil {
				a.ModelQuota = map[string]map[string]any{}
			}
			entry, ok := a.ModelQuota[name]
			if !ok || entry == nil {
				entry = map[string]any{}
				a.ModelQuota[name] = entry
			}
			entry["percent"] = 100
			// The instant the window reopens. reset_at == 0 would never expire
			// inside ModelExhausted, i.e. the model would stay invisible until
			// the next restart — so a stated instant wins, then the one the
			// usage block recorded, then local midnight.
			stated := resetAt
			if stated <= 0 {
				stated, _ = jsonNumber(entry["reset_at"])
			}
			if stated > now {
				entry["reset_at"] = stated
				entry["reset_source"] = "upstream"
			} else {
				stated = 0
				entry["reset_at"] = now + float64(SecondsUntilNextMidnight(time.Unix(int64(now), 0).Local()))
				entry["reset_source"] = "estimated"
			}
			// 6004/6008 are model-scoped: "the current model's daily usage
			// limit has been reached. Switch models or try again later."
			// Parking the whole account here is what drained a seven-account
			// pool before lunch — each account left the rotation for hours
			// because one model on it was spent, while its other models were
			// still untouched. The per-model entry above is the correct
			// parking lot; the account stays in the pool.
			modelWall = decision.Code == "model_daily_limit"
			if modelWall && stated > 0 && stateDir != "" {
				// Only what the upstream stated outlives the process; a guessed
				// midnight stays in memory. The window must survive a restart or
				// every start burns one 429 per spent account.
				_ = SetModelCap(stateDir, a.UID, name, stated, now)
			}
		}
		reset := 0.0
		if entry := a.ModelQuota[name]; entry != nil {
			reset, _ = jsonNumber(entry["reset_at"])
		}
		if cooldown <= 0 && !modelWall {
			code := decision.PlatformCode
			if reset > now {
				cooldown = int(reset - now)
			} else if code == "6004" || code == "6008" {
				cooldown = SecondsUntilNextMidnight(time.Unix(int64(now), 0).Local())
			} else {
				cooldown = 1800
			}
		}
	}
	if modelWall {
		return
	}
	if retryAfter > 0 {
		// A 429 that names its wait is more precise than any default.
		if int(retryAfter) > cooldown {
			cooldown = int(retryAfter)
		}
	}
	if cooldown > 0 {
		a.CooldownUntil = now + float64(cooldown)
	}
}

func clip(text string, limit int) string {
	if len(text) > limit {
		return text[:limit]
	}
	return text
}
