package orca2api

import "strings"

// RenderAnswer mirrors the legacy render_answer: text to hand a client,
// keeping an ask's options attached. A completion's answer is returned
// unchanged; an ask gets outside-prose first, de-duplicated question,
// 请选择：+ dash-prefixed options, then the tail.
func RenderAnswer(packed Unpacked) string {
	if !packed.IsAsk() {
		return packed.Text()
	}
	head := packed.Outside
	body := packed.Answer
	if body == "" {
		body = packed.Question
	}
	// Measured 2026-11-30: the model restates its whole plan both outside
	// and inside the envelope. When one contains the other, keep the
	// longer one only.
	left := strings.TrimSpace(head)
	right := strings.TrimSpace(body)
	if left != "" && right != "" && (strings.Contains(left, right) || strings.Contains(right, left)) {
		if len(right) >= len(left) {
			head = ""
		} else {
			body = ""
		}
	}
	lines := []string{}
	if head != "" {
		lines = append(lines, head)
	}
	if body != "" {
		lines = append(lines, body)
	}
	if len(packed.Options) > 0 {
		lines = append(lines, "", "请选择：")
		for _, option := range packed.Options {
			lines = append(lines, "- "+option)
		}
	}
	if packed.Tail != "" {
		lines = append(lines, "", packed.Tail)
	}
	out := []string{}
	for _, line := range lines {
		if line != "" {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// StripEnvelopes deletes every bare envelope of the named actions from the
// text; actions == nil means every envelope. Only the object's own braces
// are cut unless that would leave a fence holding nothing but the object.
func StripEnvelopes(text any, actions []string) string {
	body := ""
	if text != nil {
		body, _ = text.(string)
	}
	if body == "" {
		return ""
	}
	wanted := map[string]bool{}
	all := actions == nil
	for _, action := range actions {
		wanted[action] = true
	}
	cands := fetchCandidates(body)
	doomed := []candidate{}
	for _, cand := range cands {
		action := ""
		if value, ok := cand.env["action"].(string); ok {
			action = value
		}
		if all || wanted[action] {
			doomed = append(doomed, cand)
		}
	}
	if len(doomed) == 0 {
		return body
	}
	// An object that is the only thing inside its fence takes the fence
	// with it; one sharing a fence with real text is cut at its own braces.
	type spanKey struct{ lo, hi int }
	byFence := map[spanKey][]candidate{}
	for _, cand := range doomed {
		key := spanKey{cand.cutLo, cand.cutHi}
		byFence[key] = append(byFence[key], cand)
	}
	totalByFence := map[spanKey]int{}
	for _, cand := range fetchCandidates(body) {
		key := spanKey{cand.cutLo, cand.cutHi}
		totalByFence[key]++
	}
	cuts := [][2]int{}
	for key, members := range byFence {
		if key.lo < key.hi && len(members) == totalByFence[key] {
			cuts = append(cuts, [2]int{key.lo, key.hi})
			continue
		}
		for _, member := range members {
			cuts = append(cuts, [2]int{member.start, member.end + 1})
		}
	}
	return cutOut(body, 0, len(body), mergeSpans(cuts))
}

// ProseBeforeEnvelopes returns the prose preceding the first envelope of
// the named actions; actions nil means the first envelope of any action.
func ProseBeforeEnvelopes(text any, actions []string) string {
	body := ""
	if text != nil {
		body, _ = text.(string)
	}
	if body == "" {
		return ""
	}
	wanted := map[string]bool{}
	all := actions == nil
	for _, action := range actions {
		wanted[action] = true
	}
	stops := []int{}
	for _, cand := range fetchCandidates(body) {
		action := ""
		if value, ok := cand.env["action"].(string); ok {
			action = value
		}
		if all || wanted[action] {
			stops = append(stops, cand.cutLo)
		}
	}
	if len(stops) == 0 {
		return body
	}
	earliest := stops[0]
	for _, stop := range stops {
		if stop < earliest {
			earliest = stop
		}
	}
	return strings.TrimSpace(body[:earliest])
}
