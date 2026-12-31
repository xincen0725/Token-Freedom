package service

import (
	"log"
	"path/filepath"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/toolarchive"
	"github.com/xincen0725/token-freedom/internal/core/tooloutput"
)

// applyToolOutput ports the two cheap tiers of legacy
// tool_output.prepare_history over the request's tool results, in order:
//
//  1. archive (tool_archive): move older large results to disk under the
//     state dir's tool_archive/ and leave a receipt; free and lossless.
//  2. compress (tool_output): shorten what is left by shape (ls / grep / path
//     lists), never touching error traces, small or huge inputs.
//
// Legacy adapters call prepare_history on their dumped rows inside the body
// builder; Go applies it once on canonical tool messages after the loop guard
// and before dispatch, so every adapter shares one implementation. A nil
// store or both switches off leaves the request untouched.
func (r *Registry) applyToolOutput(request contracts.CanonicalRequest) contracts.CanonicalRequest {
	if r == nil || r.Settings == nil {
		return request
	}
	compressOn, archiveOn := r.Settings.ToolOutputPolicy()
	if !compressOn && !archiveOn {
		return request
	}

	work := make([]contracts.Message, len(request.Messages))
	copy(work, request.Messages)
	changed := false

	if archiveOn && r.StateDir != "" {
		root, err := filepath.Abs(filepath.Join(r.StateDir, "tool_archive"))
		if err == nil {
			rows := []map[string]any{}
			toolIndexes := []int{}
			for index, message := range work {
				if message.Role != contracts.RoleTool || message.Content == nil || *message.Content == "" {
					continue
				}
				rows = append(rows, map[string]any{"role": "tool", "content": *message.Content})
				toolIndexes = append(toolIndexes, index)
			}
			if moved := toolarchive.ArchiveOldToolResults(rows, root, toolarchive.ArchiveThresholdChars, toolarchive.ArchiveKeepRecent); moved > 0 {
				for position, index := range toolIndexes {
					if content, ok := rows[position]["content"].(string); ok && content != work[index].Text() {
						text := content
						work[index].Content = &text
						changed = true
					}
				}
				log.Printf("tool archive: %d result(s) moved to disk", moved)
			}
		}
	}

	if compressOn {
		compressed := 0
		for index := range work {
			message := work[index]
			if message.Role != contracts.RoleTool || message.Content == nil || *message.Content == "" {
				continue
			}
			updated := tooloutput.Compress(*message.Content, false)
			if updated == *message.Content {
				continue
			}
			text := updated
			work[index].Content = &text
			changed = true
			compressed++
		}
		if compressed > 0 {
			log.Printf("tool output: %d result(s) compressed", compressed)
		}
	}

	if !changed {
		return request
	}
	request.Messages = work
	return request
}
