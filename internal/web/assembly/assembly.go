// Package consoleweb assembles the P3 console page from the split blocks in
// web/. The page is served as one HTML string, exactly as legacy
// console_html() did — the differential test keeps the byte identity honest.
package consoleweb

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
)

// ErrBlockUnreadable is reported when any block cannot be read.
var ErrBlockUnreadable = errors.New("console web block unreadable")

// Blocks is one resolved set of block contents; the assembler cuts the page
// exactly at the natural boundaries. Util carries the shared helper script
// (functional slice 2+): it is emitted as its own <script> tag *before* the
// main script, so every console.js reference stays in scope.
type Blocks struct {
	Head string // DOCTYPE .. </head>
	Body string // <body> .. first <script>
	Util string // shared helpers (empty until the slice extracts them)
	JS   string // the inline main script body
}

// Assembler caches the blocks by mtime and joins them into the served page.
type Assembler struct {
	dir    string
	mu     sync.Mutex
	cached struct {
		ok     bool
		meta   [4]int64 // mtimes for head/body/util/js
		blocks Blocks
	}
}

// New returns an assembler over a web source root.
func New(dir string) *Assembler {
	return &Assembler{dir: dir}
}

// Blocks returns the current blocks, re-reading only files whose mtimes
// changed since the last read — the same refresh rule as the legacy cache.
func (a *Assembler) Blocks() (Blocks, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	names := [4]string{
		"templates/head.html", "templates/body.html",
		"static/util.js", "static/console.js",
	}
	metadata := [4]int64{}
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
	read := func(index int) (string, error) {
		data, err := os.ReadFile(filepath.Join(a.dir, filepath.FromSlash(names[index])))
		if err != nil {
			return "", err
		}
		return string(data), nil
	}
	head, err := read(0)
	if err != nil {
		return Blocks{}, err
	}
	body, err := read(1)
	if err != nil {
		return Blocks{}, err
	}
	util, err := read(2)
	if err != nil {
		return Blocks{}, err
	}
	js, err := read(3)
	if err != nil {
		return Blocks{}, err
	}
	blocks := Blocks{Head: head, Body: body, Util: util, JS: js}
	a.cached.ok = true
	a.cached.meta = metadata
	a.cached.blocks = blocks
	return blocks, nil
}

// Page assembles the full page from the blocks.
func (a *Assembler) Page() (string, error) {
	blocks, err := a.Blocks()
	if err != nil {
		return "", err
	}
	return PageFrom(blocks), nil
}

// PageFrom is the pure join shared by the server path and the tests: the
// blocks plus the CRLF wrappers the legacy file uses around each script.
// When a util block is present it becomes its own <script> before the main
// one, so the shared helpers are defined before console.js runs.
func PageFrom(blocks Blocks) string {
	util := ""
	if blocks.Util != "" {
		util = "<script>\r\n" + blocks.Util + "</script>\r\n"
	}
	return blocks.Head + blocks.Body + util + "<script>\r\n" + blocks.JS + "</script>\r\n</body>\r\n</html>\r\n"
}
