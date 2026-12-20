// Package grok — P6 seventh-slice addition: the per-turn stream
// driver that frames SSE blocks, renumbers tool-call indices densely,
// and closes an unterminated stream exactly like legacy _events.
package grok

import (
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// ToolSeats maps the upstream's own output slot index to the dense
// 0-based index the OpenAI caller aggregates on. Responses numbers every
// output item (a reasoning item occupies slot 0), so forwarding the raw
// index makes call 1 invisible to the client.
type ToolSeats struct {
	seats map[int]int
}

// NewToolSeats builds the per-turn renaming table: it must not leak
// between turns.
func NewToolSeats() *ToolSeats {
	return &ToolSeats{seats: map[int]int{}}
}

// Renumber maps the event's tool-call index into the dense seat space.
// Non-tool events pass through untouched.
func (s *ToolSeats) Renumber(event contracts.CanonicalEvent) contracts.CanonicalEvent {
	delta := event.ToolCall
	if delta == nil {
		return event
	}
	if _, ok := s.seats[delta.Index]; !ok {
		s.seats[delta.Index] = len(s.seats)
	}
	delta.Index = s.seats[delta.Index]
	return event
}

// Driver consumes a whole SSE body one block at a time (blocks split on
// a blank line; a trailing partial block is flushed), yields the
// canonical events with dense tool indices, and appends the exactly-one
// done marker if the stream never terminated.
type Driver struct {
	Seats      *ToolSeats
	buffer     string
	terminated bool
}

// NewDriver builds the per-turn driver.
func NewDriver() *Driver {
	return &Driver{Seats: NewToolSeats()}
}

// Feed ingests the next text chunk and returns the canonical events it
// completes.
func (d *Driver) Feed(text string) []contracts.CanonicalEvent {
	d.buffer += text
	events := []contracts.CanonicalEvent{}
	for {
		blank := strings.Index(d.buffer, "\n\n")
		if blank < 0 {
			break
		}
		block := d.buffer[:blank]
		d.buffer = d.buffer[blank+2:]
		for _, event := range EventsFromSSE(block) {
			if event.Type == contracts.EventTypeDone || event.Type == contracts.EventTypeError {
				// One terminator per stream: a [DONE] sentinel after a
				// completed frame must not close the renderer twice.
				if d.terminated {
					if event.Type == contracts.EventTypeDone {
						continue
					}
				} else {
					d.terminated = true
				}
			}
			events = append(events, d.Seats.Renumber(event))
		}
	}
	return events
}

// Close flushes a trailing partial block (it can be the usage/wrapper
// frame, and losing it drops accounting) and appends the fallback done
// when the stream never terminated.
func (d *Driver) Close() []contracts.CanonicalEvent {
	events := []contracts.CanonicalEvent{}
	if strings.TrimSpace(d.buffer) != "" {
		for _, event := range EventsFromSSE(d.buffer) {
			if event.Type == contracts.EventTypeDone || event.Type == contracts.EventTypeError {
				d.terminated = true
			}
			events = append(events, d.Seats.Renumber(event))
		}
		d.buffer = ""
	}
	if !d.terminated {
		d.terminated = true
		events = append(events, contracts.CanonicalEvent{
			Type: contracts.EventTypeDone, FinishReason: "stop",
		})
	}
	return events
}
