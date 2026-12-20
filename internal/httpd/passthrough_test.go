package httpd

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// stubTransport records every forwarded call and returns the canned
// response, so the passthrough shell is provable without a live legacy.
type stubTransport struct {
	calls [][]byte
	reply func(body []byte) *Response
}

func (s *stubTransport) Do(method, url string, headers map[string]string, body []byte) (*Response, error) {
	s.calls = append(s.calls, body)
	if s.reply != nil {
		return s.reply(body), nil
	}
	return &Response{StatusCode: 200, Headers: map[string]string{"content-type": "text/event-stream"}, Body: []byte("data: [DONE]\n\n")}, nil
}

func passthroughServer(t *testing.T, transport Transport) *Server {
	t.Helper()
	return &Server{
		Config: Config{
			ModelsDir:  filepath.Join(t.TempDir(), "catalog"),
			LegacyBase: "http://127.0.0.1:8800",
		},
		Legacy: transport,
	}
}

func TestPassthroughWithAPIKeysRefusesBadTokenBeforeForward(t *testing.T) {
	stub := &stubTransport{}
	srv := passthroughServer(t, stub)
	srv.Config.APIKeys = []string{"sk-good"}
	body := []byte(`{"model":"m1","messages":[{"role":"user","content":"hi"}]}`)
	req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer sk-wrong")
	req.RemoteAddr = "127.0.0.1:1"
	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", recorder.Code)
	}
	if len(stub.calls) != 0 {
		t.Fatal("bad token must not reach the legacy gateway")
	}
	if !strings.Contains(recorder.Body.String(), "invalid api key") {
		t.Fatalf("envelope wrong: %s", recorder.Body.String())
	}
}

func TestPassthroughWithAPIKeysAcceptsConfiguredToken(t *testing.T) {
	stub := &stubTransport{}
	srv := passthroughServer(t, stub)
	srv.Config.APIKeys = []string{"sk-good"}
	body := []byte(`{"model":"m1","messages":[{"role":"user","content":"hi"}]}`)
	req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer sk-good")
	req.RemoteAddr = "127.0.0.1:1"
	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	if len(stub.calls) != 1 {
		t.Fatalf("forwarded %d, want 1", len(stub.calls))
	}
}

func TestPassthroughForwardsValidVerbAtim(t *testing.T) {
	body := []byte(`{"model":"m1","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	stub := &stubTransport{}
	srv := passthroughServer(t, stub)
	req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer sk-test")
	req.RemoteAddr = "127.0.0.1:9999"
	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	if len(stub.calls) != 1 {
		t.Fatalf("forwarded %d bodies, want 1", len(stub.calls))
	}
	if !bytes.Equal(stub.calls[0], body) {
		t.Fatalf("body rewritten:\n got: %s\nwant: %s", stub.calls[0], body)
	}
	if contentType := recorder.Header().Get("Content-Type"); contentType != "text/event-stream" {
		t.Fatalf("content-type not inherited: %q", contentType)
	}
	if recorder.Body.String() != "data: [DONE]\n\n" {
		t.Fatalf("stream not passed through: %q", recorder.Body.String())
	}
}

func TestPassthroughRejectsInvalidJSONLocally(t *testing.T) {
	stub := &stubTransport{}
	srv := passthroughServer(t, stub)
	req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader([]byte("{not json")))
	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", recorder.Code)
	}
	if len(stub.calls) != 0 {
		t.Fatal("no forward must happen for invalid JSON")
	}
}

func TestPassthroughRejectsInvalidShapeLocally(t *testing.T) {
	stub := &stubTransport{}
	srv := passthroughServer(t, stub)
	// Missing messages: ParseChatRequest must refuse before reaching upstream.
	req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader([]byte(`{"model":"m1"}`)))
	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", recorder.Code)
	}
	if len(stub.calls) != 0 {
		t.Fatal("no forward must happen for an invalid shape")
	}
}

func TestPassthroughBodyTooLarge(t *testing.T) {
	stub := &stubTransport{}
	srv := passthroughServer(t, stub)
	huge := make([]byte, maxPassThroughBody+1)
	for index := range huge {
		huge[index] = ' '
	}
	body := append([]byte(`{"model":"m1","messages":[],"pad":"`), append(huge, []byte(`"}`)...)...)
	req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(body))
	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", recorder.Code)
	}
	if len(stub.calls) != 0 {
		t.Fatal("no forward for an oversized body")
	}
}

func TestPassthroughLegacyDownIs502(t *testing.T) {
	legacy := &stubTransport{reply: nil}
	srv := passthroughServer(t, legacy)
	// Override the transport to fail the connection.
	srv.Legacy = &failingTransport{}
	req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader([]byte(`{"model":"m1","messages":[{"role":"user","content":"hi"}]}`)))
	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", recorder.Code)
	}
}

type failingTransport struct{}

func (f *failingTransport) Do(method, url string, headers map[string]string, body []byte) (*Response, error) {
	return nil, io.ErrUnexpectedEOF
}
