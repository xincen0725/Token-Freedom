// Package compactionreport ports the legacy core/compaction_report.py: what
// compaction did to the current request, so the response can carry it as the
// X-Apihub-Compacted header.
package compactionreport

import (
	"strconv"
	"sync"
)

// HeaderName is the response header the report is written into.
const HeaderName = "X-Apihub-Compacted"

// Report is one request's compaction outcome, in the terms a caller can act
// on.
type Report struct {
	// Tier is summary, truncate, archive or compress — which tier actually
	// fired. Empty means nothing did.
	Tier           string
	MessagesBefore int
	MessagesAfter  int
	TokensBefore   int
	TokensAfter    int
}

// Changed reports whether the history was actually rewritten (some message
// was dropped). A tier that fired but kept every message is not worth a
// header.
func (r Report) Changed() bool {
	return r.Tier != "" && r.MessagesAfter < r.MessagesBefore
}

// Header is the value for X-Apihub-Compacted, or "" when nothing was
// rewritten.
func (r Report) Header() string {
	if !r.Changed() {
		return ""
	}
	return r.Tier + " " + strconv.Itoa(r.MessagesBefore) + "->" + strconv.Itoa(r.MessagesAfter) +
		" msgs " + strconv.Itoa(r.TokensBefore) + "->" + strconv.Itoa(r.TokensAfter) + " tok"
}

// State is one request's report slot (the legacy contextvars cell). The
// gateway serves concurrent requests, and one turn's summary must not be
// reported as another's — so a request carries its own State when it can.
type State struct {
	mu      sync.Mutex
	current *Report
}

// Reset clears the report. Called when a request starts being served.
func (s *State) Reset() {
	s.mu.Lock()
	s.current = nil
	s.mu.Unlock()
}

// Note records what one compaction tier did. Later calls win: the tier that
// actually rewrote the history is the one a caller needs to know about, and
// the cheap tiers run first. An empty tier is ignored.
func (s *State) Note(tier string, messagesBefore, messagesAfter, tokensBefore, tokensAfter int) {
	if tier == "" {
		return
	}
	s.mu.Lock()
	s.current = &Report{
		Tier:           tier,
		MessagesBefore: messagesBefore,
		MessagesAfter:  messagesAfter,
		TokensBefore:   tokensBefore,
		TokensAfter:    tokensAfter,
	}
	s.mu.Unlock()
}

// Current returns the report for the in-flight request, or nil.
func (s *State) Current() *Report {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current == nil {
		return nil
	}
	copied := *s.current
	return &copied
}

// HeaderValue is X-Apihub-Compacted for the in-flight request, or "".
func (s *State) HeaderValue() string {
	report := s.Current()
	if report == nil {
		return ""
	}
	return report.Header()
}

// defaultState is the process-level slot the legacy module-level functions
// use (the sidecar has no per-request context to carry a State).
var defaultState = &State{}

// Reset clears the default slot.
func Reset() { defaultState.Reset() }

// Note records into the default slot.
func Note(tier string, messagesBefore, messagesAfter, tokensBefore, tokensAfter int) {
	defaultState.Note(tier, messagesBefore, messagesAfter, tokensBefore, tokensAfter)
}

// Current reads the default slot.
func Current() *Report { return defaultState.Current() }

// HeaderValue reads the default slot.
func HeaderValue() string { return defaultState.HeaderValue() }
