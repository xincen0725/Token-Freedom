// Package consoleweb assembles the P3 console page from the three split
// blocks in web/. The page is served as one HTML string, exactly as legacy
// console_html() did — the assembly must reproduce the legacy page byte for
// byte, which the differential test keeps honest.
package consoleweb

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
)

// ErrBlockUnreadable is reported when any of the three blocks cannot be
// read; the surrounding read/join errors are wrapped by callers.
var ErrBlockUnreadable = errors.New("console web block unreadable")

// Blocks is one resolved triple of block contents; the assembler cuts the
// page exactly at the three natural boundaries.
type Blocks struct {
	Head string // DOCTYPE .. </head>
	Body string // <body> .. <script>
	JS   string // the inline script body
}

// Assembler reads the blocks, caches them by mtime, and joins them into the
// same byte stream legacy console_html() emitted.
type Assembler struct {
	dir    string
	mu     sync.Mutex
	cached struct {
		ok     bool
		meta   [3]int64 // mtimes for head/body/js
		blocks Blocks
	}
}

// New returns an assembler over a web source root.
func New(dir string) *Assembler {
	return &Assembler{dir: dir}
}

// Blocks returns the current triple, re-reading only files whose mtimes
// changed since the last read — the same refresh rule as the legacy cache.
func (a *Assembler) Blocks() (Blocks, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	type part struct {
		name  string
		index int
	}
	names := [3]string{"templates/head.html", "templates/body.html", "static/console.js"}
	metadata := [3]int64{}
	for index, name := range names {
		full := filepath.Join(a.dir, filepath.FromSlash(name))
		info, err := os.Stat(full)
		if err != nil {
			return Blocks{}, err
		}
		metadata[index] = info.ModTime().UnixNano()
	}
	if a.cached.ok && metadata == a.cached.meta {
		return a.cached.blocks, nil
	}
	head, err := os.ReadFile(filepath.Join(a.dir, filepath.FromSlash(names[0])))
	if err != nil {
		return Blocks{}, err
	}
	body, err := os.ReadFile(filepath.Join(a.dir, filepath.FromSlash(names[1])))
	if err != nil {
		return Blocks{}, err
	}
	js, err := os.ReadFile(filepath.Join(a.dir, filepath.FromSlash(names[2])))
	if err != nil {
		return Blocks{}, err
	}
	blocks := Blocks{Head: string(head), Body: string(body), JS: string(js)}
	a.cached.ok = true
	a.cached.meta = metadata
	a.cached.blocks = blocks
	return blocks, nil
}

// Page assembles the full page from the blocks. The wrap uses CRLF exactly
// as the legacy file does: "<script>\r\n" + js + "</script>\r\n</body>…
func (a *Assembler) Page() (string, error) {
	blocks, err := a.Blocks()
	if err != nil {
		return "", err
	}
	return PageFrom(blocks), nil
}

// PageFrom is the pure join shared by the server path and the tests: the
// three blocks plus the CRLF wrapper the legacy file uses around them.
func PageFrom(blocks Blocks) string {
	return blocks.Head + blocks.Body + "<script>\r\n" + blocks.JS + "</script>\r\n</body>\r\n</html>\r\n"
}
