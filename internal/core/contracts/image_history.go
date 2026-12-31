package contracts

import (
	"fmt"
	"strings"
)

// DefaultImageHistoryRetainRounds matches the desktop client's default
// (imageHistoryRetainRounds): keep images for the newest two user turns.
const DefaultImageHistoryRetainRounds = 2

// MaxImageVersionsPerSource caps how many copies of one image source survive
// inside the retained window (the client's MAX_VERSIONS_PER_SOURCE).
const MaxImageVersionsPerSource = 3

// ImageDroppedNote is appended (with the dropped count) when a message's
// images were omitted by TrimHistoryImages.
const ImageDroppedNote = "[此处原有 %d 张图片，已按历史上文保留轮次省略]"

// imageDroppedMarker is the note's distinctive tail: a caller replaying what
// the model saw next turn sends the note back, and recognising it keeps the
// text from growing one copy per request.
const imageDroppedMarker = "已按历史上文保留轮次省略"

// ImageTrimStats reports what TrimHistoryImages did.
type ImageTrimStats struct {
	Messages int
	Cutoff   int
	Dropped  int
	Retained int
}

// TrimHistoryImages drops images older than retainRounds user turns
// (legacy contracts.trim_history_images).
//
// Two rules, in order:
//   - Turn window: user messages are counted backwards from the end; the
//     retainRounds-th one marks the cutoff, and everything before it loses its
//     images. Fewer user messages than retainRounds means no cutoff. Tool
//     results do not count as turns.
//   - Versions per source: inside the retained window one source (keyed by
//     URL) may appear at most MaxImageVersionsPerSource times; the last ones
//     win.
//
// retainRounds <= 0 returns the messages untouched (operator "off", not the
// client's "only this turn" which is 1). Messages without images are passed
// through; only rows that lost something are copied, with the note appended
// to their content.
func TrimHistoryImages(messages []Message, retainRounds int) ([]Message, ImageTrimStats) {
	stats := ImageTrimStats{Messages: len(messages)}
	if retainRounds <= 0 || len(messages) == 0 {
		return messages, stats
	}

	cutoff := 0
	seen := 0
	for index := len(messages) - 1; index >= 0; index-- {
		if messages[index].Role == RoleUser {
			seen++
			if seen >= retainRounds {
				cutoff = index
				break
			}
		}
	}
	stats.Cutoff = cutoff

	type position struct{ index, offset int }
	positionsBySource := map[string][]position{}
	for index := cutoff; index < len(messages); index++ {
		for offset, image := range messages[index].Images {
			positionsBySource[image.URL] = append(positionsBySource[image.URL], position{index: index, offset: offset})
		}
	}
	keep := map[position]bool{}
	for _, positions := range positionsBySource {
		start := len(positions) - MaxImageVersionsPerSource
		if start < 0 {
			start = 0
		}
		for _, item := range positions[start:] {
			keep[item] = true
		}
	}

	out := make([]Message, 0, len(messages))
	for index, message := range messages {
		images := message.Images
		if len(images) == 0 {
			out = append(out, message)
			continue
		}
		kept := make([]ImageRef, 0, len(images))
		for offset, image := range images {
			if index >= cutoff && keep[position{index: index, offset: offset}] {
				kept = append(kept, image)
			}
		}
		dropped := len(images) - len(kept)
		stats.Retained += len(kept)
		if dropped == 0 {
			out = append(out, message)
			continue
		}
		stats.Dropped += dropped
		updated := message
		if len(kept) > 0 {
			updated.Images = kept
		} else {
			updated.Images = nil
		}
		note := imageDropNote(message.Content, dropped)
		updated.Content = &note
		out = append(out, updated)
	}
	return out, stats
}

// imageDropNote mirrors legacy _drop_note: strips the content, returns it
// unchanged when the marker is already present, otherwise appends the note
// (or returns the note alone when there was no text).
func imageDropNote(content *string, dropped int) string {
	text := ""
	if content != nil {
		text = strings.TrimSpace(*content)
	}
	if strings.Contains(text, imageDroppedMarker) {
		return text
	}
	note := fmt.Sprintf(ImageDroppedNote, dropped)
	if text != "" {
		return text + "\n\n" + note
	}
	return note
}
