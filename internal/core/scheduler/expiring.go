// Package scheduler — P8 expiring-credit slice: serve the allowance that
// lapses first (legacy scheduler/expiring.py).
//
// A credit pack that expires unused is money burned, so an account whose
// soonest package is about to lapse should take more traffic than one whose
// pack lasts another week. The weight is recomputed on every selection from
// the real expiry instant — not from a snapshot taken when the quota poll
// last ran — because a snapshot is up to twelve hours stale and the whole
// signal is "hours left".
//
// Shape, ported from workbuddy2api-hub AccountPool._expiry_weight after it
// was tested against a 110-account production pool:
//
//   - urgency = sqrt(window / seconds_left). Square root, not linear: with a
//     linear factor every account sitting at "0.1 days left" pins to the
//     ceiling and the ranking collapses. Square root keeps ~4x between one
//     hour and twenty hours while leaving headroom.
//   - amount = 1 + log10(1 + credits). A pack with more left is worth
//     slightly more; log compression keeps a 100k pack from dwarfing a 1k.
//   - ceiling at 100: only pathological cases (<1 min left) reach it, and a
//     hard ceiling keeps one account from taking literally every request and
//     tripping the upstream's rate limit.
//   - fade band outside the window: weight slides 2.0 -> 1.0 across a per
//     account buffer of 10-20 % of the window (mean 15 %), so an account
//     that just left the window keeps a small share instead of falling off
//     a cliff.
//
// Two rules enforced here: only packs with status == 0 (normal) count — an
// exhausted or voided pack has no remaining value to protect, and treating
// it as "expiring" would send traffic to an account that cannot serve; and
// the weight is only consulted when a pick actually happens, so a
// conversation already pinned by session stickiness is never re-shuffled
// mid-thread.
package scheduler

import (
	"math"
	"sort"
	"sync"
)

// MaxWeight: never let a typo turn the preference into "everything to one
// account".
const MaxWeight = 100.0

// MaxWindowDays is the same ceiling the reference implementation applies to
// the window itself.
const MaxWindowDays = 30.0

// FadeMin/FadeMax bound the buffer band outside the window, as a fraction of
// the window. Fixed per account inside this range so the band does not
// jitter between picks.
const (
	FadeMin = 0.10
	FadeMax = 0.20
)

// ExpiryInfo is the soonest pack that still has value and will really lapse.
type ExpiryInfo struct {
	SecondsLeft float64
	Credits     float64
}

// FadeFraction is a stable 10-20 % buffer for one account, derived from the
// uid rather than random, so the same account gets the same band every time
// — a band that moved would make the weight jump around and the preference
// would look like noise.
func FadeFraction(uid string) float64 {
	if uid == "" {
		return (FadeMin + FadeMax) / 2
	}
	sum := 0
	for _, r := range uid {
		sum += int(r)
	}
	bucket := sum % 11
	return FadeMin + (FadeMax-FadeMin)*(float64(bucket)/10.0)
}

func packFloat(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	}
	return 0, false
}

func packStatus(value any) int {
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case int:
		return typed
	case int64:
		return int(typed)
	}
	// A non-numeric status reads as 0 (normal), like the legacy
	// try/int()/except fallback.
	return 0
}

// SoonestExpiring is the pack that lapses soonest among those that still
// hold value.
//
// packs are maps with expire_at (epoch seconds), remain (credits left) and
// status (0 = normal). A pack with nothing left, or one that is not in the
// normal state, is skipped: it has no value to rescue, and counting it would
// send traffic to an account that cannot serve. An already-lapsed pack is
// skipped too: the value is gone, it cannot be rescued.
func SoonestExpiring(packs []map[string]any, now float64) *ExpiryInfo {
	var best *ExpiryInfo
	for _, pack := range packs {
		if pack == nil {
			continue
		}
		if packStatus(pack["status"]) != 0 {
			continue
		}
		remain, ok := packFloat(pack["remain"])
		if !ok || remain <= 0 {
			continue
		}
		expireAt, ok := packFloat(pack["expire_at"])
		if !ok || expireAt <= 0 {
			continue
		}
		seconds := expireAt - now
		if seconds <= 0 {
			continue
		}
		if best == nil || seconds < best.SecondsLeft {
			best = &ExpiryInfo{SecondsLeft: seconds, Credits: remain}
		}
	}
	return best
}

// ExpiryWeight is how much of the window's traffic this account should
// take.
//
// 1.0 means "no preference" — the account competes as an ordinary rotation
// member. Values above 1 mean it should be picked more often.
func ExpiryWeight(info *ExpiryInfo, windowDays float64, uid string) float64 {
	if info == nil {
		return 1.0
	}
	if windowDays <= 0 {
		return 1.0
	}
	if windowDays > MaxWindowDays {
		windowDays = MaxWindowDays
	}
	windowSec := windowDays * 86400.0
	seconds := info.SecondsLeft
	if seconds < 0 {
		seconds = 0
	}
	if seconds > windowSec {
		// Outside the window: only the fade band carries any preference.
		span := windowSec * FadeFraction(uid)
		if span <= 0 || seconds > windowSec+span {
			return 1.0
		}
		position := (seconds - windowSec) / span
		return 1.0 + (1.0 - position)
	}
	amount := 1.0
	if info.Credits > 0 {
		amount = 1.0 + math.Log10(1.0+info.Credits)
	}
	denominator := seconds
	if denominator < 60.0 {
		denominator = 60.0
	}
	urgency := math.Sqrt(windowSec / denominator)
	if urgency > 200.0 {
		urgency = 200.0
	}
	weight := math.Round(urgency*amount*100) / 100
	if weight < 1.0 {
		return 1.0
	}
	if weight > MaxWeight {
		return MaxWeight
	}
	return weight
}

// ExpiryWeightedAccount is one account's uid plus its credit packs.
type ExpiryWeightedAccount struct {
	UID         string
	CreditPacks []map[string]any
}

// WeightsFor is weight per account uid, for the accounts inside (or near)
// the window.
//
// Accounts with no expiring pack are simply absent from the result, which
// callers read as "weight 1.0". Kept as a map so a caller can log exactly
// which accounts got a boost without recomputing.
func WeightsFor(accounts []ExpiryWeightedAccount, windowDays, now float64) map[string]float64 {
	out := map[string]float64{}
	for _, account := range accounts {
		if account.UID == "" || account.CreditPacks == nil {
			continue
		}
		info := SoonestExpiring(account.CreditPacks, now)
		weight := ExpiryWeight(info, windowDays, account.UID)
		if weight > 1.0 {
			out[account.UID] = weight
		}
	}
	return out
}

// ShareCap caps one account's share of the expiring layer inside a rolling
// window.
//
// Without this, a single near-lapse account wins almost every pick in the
// layer and the upstream rate-limits it — the exact failure the weight
// ceiling already limits but cannot prevent, because the ceiling is
// relative.
//
// Only the expiring layer is capped. Ordinary rotation and the other account
// guards are untouched: the cap answers "how much of the *preference* may
// one account take", not "how much traffic overall".
type ShareCap struct {
	mu            sync.Mutex
	windowSeconds float64
	picks         map[string][]float64
}

// NewShareCap builds a share cap with a rolling window (60 s when 0).
func NewShareCap(windowSeconds float64) *ShareCap {
	if windowSeconds <= 0 {
		windowSeconds = 60.0
	}
	return &ShareCap{windowSeconds: windowSeconds, picks: map[string][]float64{}}
}

func (c *ShareCap) pruneLocked(now float64) {
	edge := now - c.windowSeconds
	for uid, stamps := range c.picks {
		kept := stamps[:0]
		for _, at := range stamps {
			if at >= edge {
				kept = append(kept, at)
			}
		}
		if len(kept) > 0 {
			c.picks[uid] = kept
		} else {
			delete(c.picks, uid)
		}
	}
}

// Allows: may this account take one more pick inside the layer?
//
// capPercent is 0-100; 0 (or below) means no cap. The share is computed
// against the picks recorded in this window, so the first few picks always
// pass — there is no history to exceed yet. The check is predictive: it asks
// whether adding this pick would push the account past the cap.
func (c *ShareCap) Allows(uid string, capPercent, now float64) bool {
	if capPercent <= 0 {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneLocked(now)
	total := 0
	for _, stamps := range c.picks {
		total += len(stamps)
	}
	if total <= 0 {
		return true
	}
	mine := len(c.picks[uid])
	return float64(mine+1)/float64(total+1) <= capPercent/100.0
}

// Record notes one pick in the layer.
func (c *ShareCap) Record(uid string, now float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.picks[uid] = append(c.picks[uid], now)
}

// Snapshot is the current per-uid pick counts after pruning.
func (c *ShareCap) Snapshot(now float64) map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneLocked(now)
	out := map[string]int{}
	for uid, stamps := range c.picks {
		out[uid] = len(stamps)
	}
	return out
}

// ExpiringOrder reorders new picks so the allowance that lapses first is
// spent first.
//
// Weights come from the real expiry instant on every call; a weight of 1.0
// is the ordinary rotation. Two rules keep this from becoming a stampede:
// the 60 s share cap stops one near-lapse account from taking every pick and
// tripping the upstream's rate limit; accounts at equal weight keep their
// rotation order, so the pool still spreads when nothing is expiring.
//
// When the guard is off (window 0) this is the identity function, which is
// why the default ships off: a preference nobody asked for must not
// silently reorder a working pool.
func ExpiringOrder(accounts []ExpiryWeightedAccount, windowDays, capPercent, now float64, share *ShareCap) []ExpiryWeightedAccount {
	return ExpiringOrderBy(
		accounts,
		func(a ExpiryWeightedAccount) string { return a.UID },
		func(a ExpiryWeightedAccount) []map[string]any { return a.CreditPacks },
		windowDays, capPercent, now, share,
	)
}

// ExpiringOrderBy is the generic form the adapters call: any item type with
// a uid and a pack list, returned reordered by expiry weight.
func ExpiringOrderBy[T any](
	items []T,
	uidOf func(T) string,
	packsOf func(T) []map[string]any,
	windowDays, capPercent, now float64,
	share *ShareCap,
) []T {
	usable := append([]T{}, items...)
	if windowDays <= 0 {
		return usable
	}
	weighted := make([]ExpiryWeightedAccount, 0, len(items))
	for _, item := range items {
		weighted = append(weighted, ExpiryWeightedAccount{
			UID: uidOf(item), CreditPacks: packsOf(item),
		})
	}
	weights := WeightsFor(weighted, windowDays, now)
	if len(weights) == 0 {
		return usable
	}
	if capPercent > 0 && share != nil {
		allowed := []T{}
		for _, item := range items {
			_, isWeighted := weights[uidOf(item)]
			if !isWeighted || share.Allows(uidOf(item), capPercent, now) {
				allowed = append(allowed, item)
			}
		}
		// Never let the cap empty the pool: if every weighted account is
		// capped out, the unweighted ones still serve.
		if len(allowed) == 0 {
			for _, item := range items {
				if _, isWeighted := weights[uidOf(item)]; !isWeighted {
					allowed = append(allowed, item)
				}
			}
			if len(allowed) == 0 {
				allowed = items
			}
		}
		usable = allowed
	}
	// Highest weight first; stable within equal weights, so the rotation
	// cursor still spreads traffic across equals.
	sort.SliceStable(usable, func(i, j int) bool {
		return weightOf(weights, uidOf(usable[i])) > weightOf(weights, uidOf(usable[j]))
	})
	return usable
}

func weightOf(weights map[string]float64, uid string) float64 {
	if weight, ok := weights[uid]; ok {
		return weight
	}
	return 1.0
}
