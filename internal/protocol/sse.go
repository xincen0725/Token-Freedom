// Package protocol renders SSE frames shared by the debug echo path and,
// later, the streaming v1 endpoints (P2).
package protocol

import "strings"

// Frame renders one SSE frame: each payload line gets a data: prefix,
// then the terminating blank line. The empty payload renders only the
// terminator, which valid SSE clients treat as a no-op keepalive.
func Frame(payload string) string {
	if payload == "" {
		return "\n"
	}
	lines := strings.Split(payload, "\n")
	for i, ln := range lines {
		// \r\n input normalizes to bare \n; a stray \r must not leak into
		// the wire frame because clients treat CR LF as the line terminator.
		lines[i] = "data: " + strings.TrimSuffix(ln, "\r")
	}
	return strings.Join(lines, "\n") + "\n\n"
}
