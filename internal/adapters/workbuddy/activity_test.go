package workbuddy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestWebHeadersMatchBrowserIdentity(t *testing.T) {
	headers := WebHeaders(ActivityAccount{UID: "u1", AccessToken: "tok"})
	if headers["Authorization"] != "Bearer tok" || headers["X-User-Id"] != "u1" {
		t.Fatalf("auth headers = %v", headers)
	}
	if !strings.Contains(headers["User-Agent"], "Chrome/131") || headers["Origin"] != WebOrigin {
		t.Fatalf("browser identity = %v", headers)
	}
}

func activityServer(t *testing.T, createBody string, sessionBody string, status string) (*httptest.Server, *[]string, *sync.Mutex) {
	t.Helper()
	calls := []string{}
	var mu sync.Mutex
	record := func(name string) {
		mu.Lock()
		calls = append(calls, name)
		mu.Unlock()
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case r.Method == "POST" && path == "/console/as/conversations/":
			record("create")
			body := map[string]any{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["conversationOrigin"] != "workbuddy-app" {
				t.Errorf("create body = %v", body)
			}
			_, _ = w.Write([]byte(createBody))
		case r.Method == "GET" && strings.HasSuffix(path, "/session"):
			record("session")
			_, _ = w.Write([]byte(sessionBody))
		case r.Method == "GET" && strings.HasPrefix(path, "/console/as/conversations/"):
			record("status")
			if status != "" {
				_, _ = w.Write([]byte(`{"data":{"status":"` + status + `"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":{"status":"completed"}}`))
		case r.Method == "POST" && strings.HasSuffix(path, "/stop"):
			record("stop")
			_, _ = w.Write([]byte(`{}`))
		case r.Method == "POST" && strings.HasSuffix(path, "/delete"):
			record("delete")
			_, _ = w.Write([]byte(`{}`))
		case path == "/acp" && r.Method == "GET":
			record("acp-open")
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Acp-Connection-Id", "cid1")
			w.WriteHeader(200)
			flusher, _ := w.(http.Flusher)
			_, _ = w.Write([]byte("data: {\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"update\":{\"sessionUpdate\":\"agent_message_chunk\"}}}\n\n"))
			if flusher != nil {
				flusher.Flush()
			}
			<-r.Context().Done()
		case path == "/acp" && r.Method == "POST":
			body := map[string]any{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			method, _ := body["method"].(string)
			record("acp:" + method)
			if r.Header.Get("Acp-Connection-Id") != "cid1" {
				w.WriteHeader(404)
				return
			}
			w.WriteHeader(202)
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(404)
		}
	}))
	return server, &calls, &mu
}

func snapshotCalls(calls *[]string, mu *sync.Mutex) []string {
	mu.Lock()
	defer mu.Unlock()
	return append([]string{}, *calls...)
}

func TestRunAcpTurnDrivesHandshakeAndCountsEvents(t *testing.T) {
	server, calls, mu := activityServer(t,
		`{"data":{"id":"conv1"}}`,
		`{"data":{"link":"","token":"tok","sessionId":"sid","cwd":"/workspace"}}`, "")
	defer server.Close()
	var channel *AcpChannel
	factory := func(link, token, userAgent string) *AcpChannel {
		channel = NewAcpChannel(link, token, userAgent, 5)
		return channel
	}
	poll := func() any {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if channel != nil && channel.Updates > 0 {
				return "completed"
			}
			time.Sleep(10 * time.Millisecond)
		}
		return "completed"
	}
	result := RunAcpTurn(server.URL+"/acp", "tok", "sid", "/workspace", "Hi", WebUserAgent, poll, 5, 0.02, "m", factory)
	if ok, _ := result["ok"].(bool); !ok {
		t.Fatalf("result = %+v", result)
	}
	if result["status"] != "completed" {
		t.Fatalf("status = %v", result["status"])
	}
	if events, _ := result["events"].(int); events < 1 {
		t.Fatalf("events = %v, want >= 1", result["events"])
	}
	if chunks, _ := result["chunks"].(int); chunks < 1 {
		t.Fatalf("chunks = %v, want >= 1", result["chunks"])
	}
	seen := strings.Join(snapshotCalls(calls, mu), ",")
	for _, want := range []string{"acp-open", "acp:initialize", "acp:session/load", "acp:session/set_model", "acp:session/prompt"} {
		if !strings.Contains(seen, want) {
			t.Errorf("calls %q missing %s", seen, want)
		}
	}
}

func TestRunAcpTurnReportsInvalidLink(t *testing.T) {
	result := RunAcpTurn("not a url", "tok", "sid", "", "Hi", WebUserAgent, nil, 1, 0, "", nil)
	if ok, _ := result["ok"].(bool); ok {
		t.Fatalf("invalid link succeeded: %+v", result)
	}
	if errText, _ := result["error"].(string); !strings.Contains(errText, "沙箱地址不可用") {
		t.Fatalf("error = %q", result["error"])
	}
}

func TestDailyActivityHappyPathReleasesWithStopOnly(t *testing.T) {
	server, calls, mu := activityServer(t,
		`{"data":{"id":"conv1"}}`, `{"data":{}}`, "")
	defer server.Close()
	// The session endpoint must return the test server's own acp link.
	original := WebConversationsURL
	originalOrigin := WebOrigin
	WebConversationsURL = server.URL + "/console/as/conversations/"
	WebOrigin = server.URL
	defer func() { WebConversationsURL = original; WebOrigin = originalOrigin }()

	// Replace the handler's session response with a link to the local acp.
	sessionServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/session") {
			_, _ = w.Write([]byte(`{"data":{"link":"` + server.URL + `/acp","token":"tok","sessionId":"sid"}}`))
			return
		}
		// delegate to the main handler by proxy
		request, _ := http.NewRequest(r.Method, server.URL+r.URL.Path, r.Body)
		for key, values := range r.Header {
			for _, value := range values {
				request.Header.Add(key, value)
			}
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			w.WriteHeader(502)
			return
		}
		defer response.Body.Close()
		for key, values := range response.Header {
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
		w.WriteHeader(response.StatusCode)
		buf := make([]byte, 4096)
		for {
			n, readErr := response.Body.Read(buf)
			if n > 0 {
				_, _ = w.Write(buf[:n])
				if flusher, ok := w.(http.Flusher); ok {
					flusher.Flush()
				}
			}
			if readErr != nil {
				return
			}
		}
	}))
	defer sessionServer.Close()
	WebConversationsURL = sessionServer.URL + "/console/as/conversations/"

	result := DailyActivity(ActivityAccount{UID: "u1", AccessToken: "tok"}, "", "", 5)
	if ok, _ := result["ok"].(bool); !ok {
		t.Fatalf("result = %+v", result)
	}
	if result["phase"] != "turn" || result["conversation"] != "conv1" || result["model"] != ActivityDefaultModel {
		t.Fatalf("result metadata = %+v", result)
	}
	if message, _ := result["message"].(string); !strings.Contains(message, "网页活跃跑完") {
		t.Fatalf("message = %v", result["message"])
	}
	seen := strings.Join(snapshotCalls(calls, mu), ",")
	if !strings.Contains(seen, "stop") {
		t.Errorf("release stop not called: %s", seen)
	}
	if strings.Contains(seen, "delete") {
		t.Errorf("successful run should keep the conversation (no delete): %s", seen)
	}
}

func TestDailyActivityCreateFailureAndSessionFailure(t *testing.T) {
	server, _, _ := activityServer(t,
		`{"code":"10105","msg":"会话数量达上限"}`, `{"data":{}}`, "")
	defer server.Close()
	original := WebConversationsURL
	originalOrigin := WebOrigin
	WebConversationsURL = server.URL + "/console/as/conversations/"
	WebOrigin = server.URL
	defer func() { WebConversationsURL = original; WebOrigin = originalOrigin }()

	result := DailyActivity(ActivityAccount{UID: "u1", AccessToken: "tok"}, "", "", 5)
	if ok, _ := result["ok"].(bool); ok || result["phase"] != "create" {
		t.Fatalf("create failure = %+v", result)
	}
	if limit, _ := result["limit"].(bool); !limit {
		t.Fatalf("limit flag = %v", result["limit"])
	}
	if retryable, _ := result["retryable"].(bool); retryable {
		t.Fatalf("retryable = %v, want false", result["retryable"])
	}

	// Create succeeds but the session has no link/token: phase session, delete+stop called.
	server2, calls2, mu2 := activityServer(t, `{"data":{"id":"conv1"}}`, `{"data":{}}`, "")
	defer server2.Close()
	WebConversationsURL = server2.URL + "/console/as/conversations/"
	result = DailyActivity(ActivityAccount{UID: "u1", AccessToken: "tok"}, "", "", 5)
	if ok, _ := result["ok"].(bool); ok || result["phase"] != "session" {
		t.Fatalf("session failure = %+v", result)
	}
	seen := strings.Join(snapshotCalls(calls2, mu2), ",")
	if !strings.Contains(seen, "stop") || !strings.Contains(seen, "delete") {
		t.Fatalf("failed session should release with delete: %s", seen)
	}
}
