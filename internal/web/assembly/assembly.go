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
// exactly at the natural boundaries. Util, API, Pages and Shell carry the
// shared helper, data-facing, page-render and shell scripts (functional
// slices 2-5): each is emitted as its own <script> tag *before* the main
// script, so every main-script reference stays in scope and browser
// behaviour matches a single file.
type Blocks struct {
	Head  string // DOCTYPE .. </head>
	Body  string // <body> .. first <script>
	Util  string // shared helpers (slice 2)
	API   string // data-facing load functions (slice 3)
	Pages string // page-facing render functions (slice 4)
	Shell string // sidebar/nav/platform-switch shell (slice 5)
	JS    string // the inline main script body
}

// Assembler caches the blocks by mtime and joins them into the served page.
type Assembler struct {
	dir    string
	mu     sync.Mutex
	cached struct {
		ok     bool
		meta   [7]int64 // mtimes for head/body/util/api/pages/shell/js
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
	names := [7]string{
		"templates/head.html", "templates/body.html",
		"static/util.js", "static/api.js", "static/pages.js",
		"static/shell.js", "static/console.js",
	}
	metadata := [7]int64{}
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
	values := [7]string{}
	for index := range values {
		data, err := os.ReadFile(filepath.Join(a.dir, filepath.FromSlash(names[index])))
		if err != nil {
			return Blocks{}, err
		}
		values[index] = string(data)
	}
	blocks := Blocks{
		Head: values[0], Body: values[1], Util: values[2], API: values[3],
		Pages: values[4], Shell: values[5], JS: values[6],
	}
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
// Util, API, Pages and Shell become their own <script> tags *before* the
// main one.
func PageFrom(blocks Blocks) string {
	prefix := ""
	if blocks.Util != "" {
		prefix += "<script>\r\n" + blocks.Util + "</script>\r\n"
	}
	if blocks.API != "" {
		prefix += "<script>\r\n" + blocks.API + "</script>\r\n"
	}
	if blocks.Pages != "" {
		prefix += "<script>\r\n" + blocks.Pages + "</script>\r\n"
	}
	if blocks.Shell != "" {
		prefix += "<script>\r\n" + blocks.Shell + "</script>\r\n"
	}
	return blocks.Head + blocks.Body + prefix + "<script>\r\n" + blocks.JS + "</script>\r\n</body>\r\n</html>\r\n"
}
