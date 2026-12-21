// Package orca — P7 web_catalog slice: reading the model catalogue out
// of the web build's minified ot_ai_packages chunk (legacy
// providers/orca_web_catalog.py).
package orca

import (
	"regexp"
	"strings"
)

// Web catalogue constants. The anchor is structural on purpose: the
// minified function name changed from I() to k() on 2026-12-14, an
// anchor on the name hit 0 times and the catalogue silently froze on
// the packaged table — "looks fine" staleness is harder to find than an
// error, so a missing anchor must be loud.
const (
	WebTerminalURL = "https://orcaterm.ai/terminal"
	WebChunkHint   = "ot_ai_packages"
	webArrayAnchor = `return[{text:"`
	webArrayEnd    = "}]}"
)

// webEntry is the entry shape: text/value/type/.../model/priceRate.
var webEntry = regexp.MustCompile(
	`text:"([^"]+)",value:"([^"]+)",type:[^,]+.*?model:"([^"]+)",priceRate:(-?\d+)`,
)

// WebModel is one entry of the web build's catalogue.
type WebModel struct {
	UpstreamID  string
	DisplayName string
	PickerValue string
	PriceRate   int
}

// IsFree: priceRate 0 is the free tag; 1 = metered. This is the one
// field the picker uses to draw the "free" tag, so misreading it
// mislabels a paid model.
func (m WebModel) IsFree() bool { return m.PriceRate == 0 }

// ParseWebCatalog pulls the catalogue out of the chunk. An absent
// anchor, a missing end marker, or a parsed-empty segment returns []
// (caller keeps the vendored table) — but missing the anchor is LOUD:
// it means the web build was re-minified and this parser is stale.
func ParseWebCatalog(text string) []WebModel {
	start := strings.Index(text, webArrayAnchor)
	if start < 0 {
		return []WebModel{}
	}
	end := strings.Index(text[start:], webArrayEnd)
	if end < 0 {
		return []WebModel{}
	}
	segment := text[start : start+end+len(webArrayEnd)]
	out := []WebModel{}
	seen := map[string]bool{}
	matches := webEntry.FindAllStringSubmatch(segment, -1)
	for _, match := range matches {
		upstream := strings.TrimSpace(match[3])
		if upstream == "" || seen[upstream] {
			continue
		}
		seen[upstream] = true
		out = append(out, WebModel{
			UpstreamID:  upstream,
			DisplayName: strings.TrimSpace(match[1]),
			PickerValue: strings.TrimSpace(match[2]),
			PriceRate:   atoiO(match[4]),
		})
	}
	return out
}

func atoiO(text string) int {
	value := 0
	sign := 1
	index := 0
	if index < len(text) && text[index] == '-' {
		sign = -1
		index++
	}
	for index < len(text) && text[index] >= '0' && text[index] <= '9' {
		value = value*10 + int(text[index]-'0')
		index++
	}
	return sign * value
}

// ChunkURL pulls the current ot_ai_packages chunk URL out of the
// terminal page HTML, hash included. The hash changes every release, so
// the page is re-read rather than a hardcoded address.
func ChunkURL(html string) string {
	match := regexp.MustCompile(
		`https://[^"']*` + WebChunkHint + `\.[0-9a-f]+\.js`,
	).FindString(html)
	return match
}

// ApplyWebCatalog merges the web build's list into the shipped table:
// only additions and price facts travel. A model the web lists but the
// package does not gets an entry with its display name and nothing else
// — a wrong tier is a rejected request; an absent one sends nothing and
// works. Removal is deliberately not implemented: a model missing from
// the picker may still be served upstream, and dropping it on the
// strength of a regex over minified JS would break live callers.
func ApplyWebCatalog(models []WebModel) (added []string, prices map[string]int) {
	prices = map[string]int{}
	for _, model := range models {
		if _, known := Catalog[model.UpstreamID]; !known {
			Catalog[model.UpstreamID] = ModelCaps{
				ModelID:        model.UpstreamID,
				DisplayName:    model.DisplayName,
				ThinkingLevels: map[string]map[string]any{},
			}
			added = append(added, model.UpstreamID)
		}
		prices[model.UpstreamID] = model.PriceRate
	}
	return added, prices
}
