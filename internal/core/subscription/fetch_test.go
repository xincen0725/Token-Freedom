package subscription_test

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/subscription"
)

const fetchBody = "http://10.0.0.1:3128#node-a\nsocks5://10.0.0.2:1080\nss://YWVzLTEyOC1nY206cGFzcw==@9.9.9.9:443#ss-node\n"

// TestFetchDownloadsParsesAndSendsLegacyHeaders: Fetch downloads with the
// clash.meta UA and Accept */*, follows redirects, strips a sub: prefix, maps
// a failing status to "下载失败：HTTP <code>" and a closed port to a
// "下载失败：" error — the ported legacy subscription.fetch contract.
func TestFetchDownloadsParsesAndSendsLegacyHeaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sub":
			if r.Header.Get("User-Agent") != subscription.FetchUserAgent || r.Header.Get("Accept") != "*/*" {
				t.Errorf("headers = UA %q Accept %q", r.Header.Get("User-Agent"), r.Header.Get("Accept"))
			}
			if subscription.FetchUserAgent != "clash.meta/1.18.0 mihomo/1.18.0" {
				t.Errorf("FetchUserAgent = %q", subscription.FetchUserAgent)
			}
			_, _ = w.Write([]byte(fetchBody))
		case "/redir":
			http.Redirect(w, r, "/sub", http.StatusFound)
		case "/base64":
			_, _ = w.Write([]byte(base64.StdEncoding.EncodeToString([]byte("socks5://10.0.0.9:1080#b64-node\n"))))
		case "/bad":
			w.WriteHeader(http.StatusBadGateway)
		case "/slow":
			time.Sleep(250 * time.Millisecond)
			_, _ = w.Write([]byte(fetchBody))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	result := subscription.Fetch(server.URL+"/sub", 5, "")
	if result.Error != "" || result.Source != server.URL+"/sub" {
		t.Fatalf("fetch = error %q source %q", result.Error, result.Source)
	}
	usable := result.Usable()
	if len(usable) != 2 || usable[0].Name != "node-a" || usable[0].URL != "http://10.0.0.1:3128" ||
		usable[1].Name != "10.0.0.2:1080" || usable[1].URL != "socks5://10.0.0.2:1080" {
		t.Fatalf("usable = %+v", usable)
	}
	skipped := result.Skipped()
	if len(skipped) != 1 || skipped[0].Name != "ss-node" {
		t.Fatalf("skipped = %+v", skipped)
	}

	// sub: prefix is stripped before dialling and from the reported source.
	result = subscription.Fetch("sub:"+server.URL+"/sub", 5, "")
	if result.Error != "" || result.Source != server.URL+"/sub" || len(result.Usable()) != 2 {
		t.Fatalf("sub: fetch = %q source %q", result.Error, result.Source)
	}
	// Redirects are followed.
	result = subscription.Fetch(server.URL+"/redir", 5, "")
	if result.Error != "" || len(result.Usable()) != 2 || result.Source != server.URL+"/redir" {
		t.Fatalf("redirect fetch = %q usable %d source %q", result.Error, len(result.Usable()), result.Source)
	}
	// A base64 body is decoded by the parser.
	result = subscription.Fetch(server.URL+"/base64", 5, "")
	if result.Error != "" || len(result.Usable()) != 1 || result.Usable()[0].Name != "b64-node" || result.Usable()[0].URL != "socks5://10.0.0.9:1080" {
		t.Fatalf("base64 fetch = %q %+v", result.Error, result.Usable())
	}
	// Status >= 400 becomes 下载失败：HTTP <code>.
	result = subscription.Fetch(server.URL+"/bad", 5, "")
	if result.Error != "下载失败：HTTP 502" || result.Source != server.URL+"/bad" || len(result.Usable()) != 0 {
		t.Fatalf("bad status = %q source %q", result.Error, result.Source)
	}
	// The legacy signature accepts proxy but never dials through it: an
	// unreachable proxy value changes nothing.
	result = subscription.Fetch(server.URL+"/sub", 5, "http://127.0.0.1:1")
	if result.Error != "" || len(result.Usable()) != 2 {
		t.Fatalf("proxy parameter must be ignored like legacy: %q", result.Error)
	}
	// A zero timeout uses the 20 s default; an explicit tiny timeout fires.
	if result := subscription.Fetch(server.URL+"/sub", 0, ""); result.Error != "" {
		t.Fatalf("zero timeout fetch: %q", result.Error)
	}
	started := time.Now()
	result = subscription.Fetch(server.URL+"/slow", 0.05, "")
	if !strings.HasPrefix(result.Error, "下载失败：") || len(result.Usable()) != 0 {
		t.Fatalf("slow fetch = %q", result.Error)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("tiny timeout did not fire: %v", elapsed)
	}
	// An unparsable URL is reported as a download failure, not a panic.
	if result := subscription.Fetch("http://[::1", 5, ""); !strings.HasPrefix(result.Error, "下载失败：") {
		t.Fatalf("bad url = %q", result.Error)
	}

	// A closed port is a download failure with the source preserved.
	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closed.URL + "/sub"
	closed.Close()
	result = subscription.Fetch(closedURL, 5, "")
	if !strings.HasPrefix(result.Error, "下载失败：") || result.Error == "下载失败：" || result.Source != closedURL || len(result.Usable()) != 0 {
		t.Fatalf("closed port = %q source %q", result.Error, result.Source)
	}
}
