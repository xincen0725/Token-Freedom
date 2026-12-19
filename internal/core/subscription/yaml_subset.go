package subscription

import (
	"fmt"
	"strconv"
	"strings"
)

// parseYAML is a minimal YAML-subset reader sufficient for the Clash
// subscription shape this package consumes:
//
//	proxies:
//	  - name: 香港 01
//	    type: http
//	    server: 1.2.3.4
//	    port: 8080
//
// One list (`proxies`) of flat map rows with scalar values. Anchors, tags,
// flow collections and multi-level nesting are deliberately out of scope;
// the legacy code called PyYAML safe_load, the Go core stays
// dependency-free, and machine-generated subscription YAML never uses those
// features. A construct outside the subset is a parse error, which is what
// the legacy "YAML 解析失败：..." path reported for malformed input.
func parseYAML(text string) (map[string]any, error) {
	root := map[string]any{}
	var proxies []any
	var currentRow map[string]any
	dashIndent := -1

	for lineNo, raw := range strings.Split(text, "\n") {
		lineNo++
		if strings.Contains(raw, "\t") {
			return nil, fmt.Errorf("line %d: tabs are not allowed in this YAML subset", lineNo)
		}
		trimmed := strings.TrimRight(raw, " \r")
		if strings.TrimSpace(trimmed) == "" {
			continue
		}
		indent := 0
		for indent < len(trimmed) && trimmed[indent] == ' ' {
			indent++
		}
		content := trimmed[indent:]
		if strings.HasPrefix(content, "#") || content == "---" || content == "..." {
			continue
		}

		if strings.HasPrefix(content, "-") && (len(content) == 1 || content[1] == ' ') {
			// New row. Nested sub-lists (e.g. under ws-opts) are unsupported
			// inside proxy rows for the subset; treat a second dash level as an
			// error rather than guessing.
			if dashIndent >= 0 && indent <= dashIndent {
				currentRow = nil
			}
			if dashIndent == -1 {
				dashIndent = indent
			}
			if indent != dashIndent {
				return nil, fmt.Errorf("line %d: nested lists are not supported in this YAML subset", lineNo)
			}
			currentRow = map[string]any{}
			proxies = append(proxies, currentRow)
			rest := strings.TrimSpace(content[1:])
			if rest == "" {
				continue // first key comes on the next continuation line
			}
			if err := applyKV(currentRow, rest, lineNo); err != nil {
				return nil, err
			}
			continue
		}

		// Continuation key of the current row, or a top-level key.
		if currentRow == nil && indent == 0 {
			key, value, ok := splitKV(content)
			if !ok {
				return nil, fmt.Errorf("line %d: expected 'key: value', got %q", lineNo, content)
			}
			if key == "proxies" && strings.TrimSpace(value) == "" {
				continue // the list opens on the next indented lines
			}
			root[key] = scalarValue(strings.TrimSpace(value))
			continue
		}
		if currentRow != nil && indent > dashIndent {
			if err := applyKV(currentRow, content, lineNo); err != nil {
				return nil, err
			}
			continue
		}
		if len(proxies) == 0 {
			return nil, fmt.Errorf("line %d: unexpected indented content %q", lineNo, content)
		}
		return nil, fmt.Errorf("line %d: unexpected indentation %q", lineNo, content)
	}

	if proxies != nil {
		root["proxies"] = proxies
	}
	return root, nil
}

func applyKV(row map[string]any, content string, lineNo int) error {
	key, value, ok := splitKV(content)
	if !ok {
		return fmt.Errorf("line %d: expected 'key: value', got %q", lineNo, content)
	}
	row[strings.TrimSpace(key)] = scalarValue(strings.TrimSpace(value))
	return nil
}

func scalarValue(text string) any {
	text = strings.TrimSpace(text)
	switch text {
	case "":
		return ""
	case "true":
		return true
	case "false":
		return false
	}
	if strings.HasPrefix(text, `"`) && strings.HasSuffix(text, `"`) {
		if unquoted, err := strconv.Unquote(text); err == nil {
			return unquoted
		}
	}
	if strings.HasPrefix(text, "'") && strings.HasSuffix(text, "'") {
		return strings.TrimSuffix(strings.TrimPrefix(text, "'"), "'")
	}
	if num, err := strconv.Atoi(text); err == nil {
		return num
	}
	return text
}

func splitKV(line string) (string, string, bool) {
	idx := strings.Index(line, ":")
	if idx < 0 {
		return "", "", false
	}
	return strings.TrimSpace(line[:idx]), strings.TrimSpace(line[idx+1:]), true
}
