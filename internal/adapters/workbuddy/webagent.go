// Package workbuddy — web activity ACP turn runner (legacy
// providers/workbuddy_webagent.py).
//
// Transport is streamable HTTP, not WebSocket:
//  1. GET {link} with Accept: text/event-stream and the sandbox bearer token ->
//     the response carries Acp-Connection-Id;
//  2. POST {link} with that header and a JSON-RPC body -> 202;
//  3. the SSE stream carries session/update events while the agent works;
//  4. the caller polls the console API for conversation state and stops at
//     completed (or failed / error).
//
// Only initialize, session/load, an optional session/set_model, session/prompt
// and the status poll loop are here.
package workbuddy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Protocol constants.
const (
	AcpProtocolVersion   = 1
	SandboxReadyAttempts = 8
	SandboxReadyDelay    = 3.0
)

// AcpError is a refused channel or JSON-RPC failure.
type AcpError struct{ Message string }

func (e *AcpError) Error() string { return e.Message }

func acpErrorf(format string, args ...any) *AcpError {
	return &AcpError{Message: fmt.Sprintf(format, args...)}
}

// AcpChannel is one SSE stream for updates, plus short POSTs for requests.
type AcpChannel struct {
	Link         string
	Token        string
	UserAgent    string
	Timeout      float64
	ConnectionID string
	Events       chan any
	Updates      int
	Chunks       int
	stop         chan struct{}
	closeOnce    sync.Once
	client       *http.Client
	response     *http.Response
	cancel       context.CancelFunc
}

// NewAcpChannel builds a channel; timeout <= 0 uses 30 seconds.
func NewAcpChannel(link, token, userAgent string, timeout float64) *AcpChannel {
	if timeout <= 0 {
		timeout = 30.0
	}
	return &AcpChannel{
		Link: link, Token: token, UserAgent: userAgent, Timeout: timeout,
		Events: make(chan any, 256), stop: make(chan struct{}),
	}
}

func (c *AcpChannel) target() (string, string, error) {
	parsed, err := url.Parse(c.Link)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", "", acpErrorf("沙箱地址不可用: %q", c.Link)
	}
	path := parsed.Path
	if path == "" {
		path = "/"
	}
	return parsed.Scheme + "://" + parsed.Host, path, nil
}

// Open opens the SSE stream and returns the server-assigned connection id.
func (c *AcpChannel) Open() (string, error) {
	base, path, err := c.target()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithCancel(context.Background())
	request, err := http.NewRequestWithContext(ctx, "GET", base+path, nil)
	if err != nil {
		cancel()
		return "", acpErrorf("SSE 通道连接失败: %v", err)
	}
	request.Header.Set("Accept", "text/event-stream")
	request.Header.Set("Authorization", "Bearer "+c.Token)
	request.Header.Set("User-Agent", c.UserAgent)
	c.client = &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: time.Duration(c.Timeout * float64(time.Second))}}
	response, err := c.client.Do(request)
	if err != nil {
		cancel()
		return "", acpErrorf("SSE 通道连接失败: %v", err)
	}
	if response.StatusCode != 200 {
		response.Body.Close()
		cancel()
		return "", acpErrorf("SSE 通道返回 HTTP %d", response.StatusCode)
	}
	connectionID := response.Header.Get("Acp-Connection-Id")
	if connectionID == "" {
		response.Body.Close()
		cancel()
		return "", acpErrorf("SSE 通道没有返回 Acp-Connection-Id")
	}
	c.ConnectionID = connectionID
	c.response = response
	c.cancel = cancel
	go c.readEvents(response)
	return connectionID, nil
}

func (c *AcpChannel) readEvents(response *http.Response) {
	reader := bufio.NewScanner(response.Body)
	reader.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	defer func() {
		_ = response.Body.Close()
		select {
		case c.Events <- nil:
		case <-c.stop:
		}
	}()
	for reader.Scan() {
		select {
		case <-c.stop:
			return
		default:
		}
		text := strings.TrimSpace(reader.Text())
		if !strings.HasPrefix(text, "data:") {
			continue
		}
		payload := strings.TrimSpace(text[5:])
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var message any
		if err := json.Unmarshal([]byte(payload), &message); err != nil {
			continue
		}
		object, ok := message.(map[string]any)
		if !ok {
			continue
		}
		if object["method"] == "session/update" {
			params, _ := object["params"].(map[string]any)
			update, _ := params["update"].(map[string]any)
			c.Updates++
			if update["sessionUpdate"] == "agent_message_chunk" {
				c.Chunks++
			}
		}
		select {
		case c.Events <- object:
		case <-c.stop:
			return
		}
	}
	if err := reader.Err(); err != nil {
		select {
		case c.Events <- map[string]any{"__stream_error__": err.Error()}:
		case <-c.stop:
		}
	}
}

// Request sends one JSON-RPC request on a fresh client and returns its status.
func (c *AcpChannel) Request(method string, params map[string]any, requestID int) (int, error) {
	base, path, err := c.target()
	if err != nil {
		return 0, err
	}
	if c.client == nil && c.response == nil {
		return 0, acpErrorf("通道尚未打开")
	}
	body := map[string]any{
		"jsonrpc": "2.0", "id": requestID, "method": method, "params": params,
	}
	raw, _ := json.Marshal(body)
	request, err := http.NewRequest("POST", base+path, bytes.NewReader(raw))
	if err != nil {
		return 0, acpErrorf("%s 发送失败: %v", method, err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("Acp-Connection-Id", c.ConnectionID)
	request.Header.Set("Authorization", "Bearer "+c.Token)
	request.Header.Set("User-Agent", c.UserAgent)
	client := &http.Client{Timeout: time.Duration(c.Timeout * float64(time.Second))}
	response, err := client.Do(request)
	if err != nil {
		return 0, acpErrorf("%s 发送失败: %v", method, err)
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	if response.StatusCode != 200 && response.StatusCode != 202 {
		return 0, acpErrorf("%s 返回 HTTP %d", method, response.StatusCode)
	}
	return response.StatusCode, nil
}

// Close stops the reader and closes the stream.
func (c *AcpChannel) Close() {
	c.closeOnce.Do(func() {
		close(c.stop)
		if c.cancel != nil {
			c.cancel()
		}
		if c.response != nil {
			_ = c.response.Body.Close()
		}
	})
}

// RunTurn drives one turn and waits for the conversation to report completed.
// pollStatus is the caller's view of conversation state; completed ends the
// wait, failed/error ends it with a reason; a turn that never reaches either is
// a timeout carrying the last seen status. waitSeconds <= 0 uses 120.
func RunAcpTurn(
	link, token, sessionID, cwd, prompt, userAgent string,
	pollStatus func() any,
	waitSeconds, pollInterval float64,
	model string,
	channelFactory func(link, token, userAgent string) *AcpChannel,
) map[string]any {
	started := time.Now()
	if waitSeconds <= 0 {
		waitSeconds = 120
	}
	factory := channelFactory
	if factory == nil {
		factory = func(link, token, userAgent string) *AcpChannel {
			return NewAcpChannel(link, token, userAgent, 30.0)
		}
	}
	channel := factory(link, token, userAgent)
	status, errorText := "", ""
	finished := false
	defer func() { channel.Close() }()
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				errorText = fmt.Sprint(recovered)
			}
		}()
		opened := false
		for attempt := 0; attempt < SandboxReadyAttempts; attempt++ {
			_, openErr := channel.Open()
			if openErr == nil {
				_, openErr = channel.Request("initialize", map[string]any{
					"protocolVersion": AcpProtocolVersion, "clientCapabilities": map[string]any{},
				}, 1)
			}
			if openErr == nil {
				opened = true
				break
			}
			if attempt+1 >= SandboxReadyAttempts {
				errorText = openErr.Error()
				return
			}
			message := openErr.Error()
			if !strings.Contains(message, "404") && !strings.Contains(message, "连接失败") {
				errorText = message
				return
			}
			channel.Close()
			time.Sleep(time.Duration(SandboxReadyDelay * float64(time.Second)))
			channel = factory(link, token, userAgent)
		}
		if !opened {
			errorText = "沙箱在重试窗口内没有就绪"
			return
		}
		cwdValue := cwd
		if cwdValue == "" {
			cwdValue = "/workspace"
		}
		if _, err := channel.Request("session/load", map[string]any{
			"sessionId": sessionID, "cwd": cwdValue, "mcpServers": []any{},
		}, 2); err != nil {
			errorText = err.Error()
			return
		}
		if model != "" {
			if _, err := channel.Request("session/set_model", map[string]any{
				"sessionId": sessionID, "model": model,
			}, 3); err != nil {
				errorText = err.Error()
				return
			}
		}
		if _, err := channel.Request("session/prompt", map[string]any{
			"sessionId": sessionID,
			"prompt":    []any{map[string]any{"type": "text", "text": prompt}},
		}, 4); err != nil {
			errorText = err.Error()
			return
		}
		deadline := time.Now().Add(time.Duration(maxFloat(1.0, waitSeconds) * float64(time.Second)))
		for time.Now().Before(deadline) {
			if pollStatus != nil {
				status = ""
				func() {
					defer func() { _ = recover() }()
					status = pythonStr(pollStatus())
				}()
				if status == "completed" {
					finished = true
					break
				}
				if status == "failed" || status == "error" {
					errorText = "会话状态=" + status
					break
				}
			}
			if pollInterval > 0 {
				time.Sleep(time.Duration(pollInterval * float64(time.Second)))
			}
		}
	}()
	elapsedMS := int(time.Since(started).Seconds() * 1000)
	if status == "" && pollStatus != nil {
		func() {
			defer func() { _ = recover() }()
			status = pythonStr(pollStatus())
		}()
	}
	if !finished && errorText == "" {
		display := status
		if display == "" {
			display = "未知"
		}
		errorText = fmt.Sprintf("会话在 %ds 内没有跑完（状态=%s）", int(waitSeconds), display)
	}
	return map[string]any{
		"ok":         finished && errorText == "",
		"status":     status,
		"events":     channel.Updates,
		"chunks":     channel.Chunks,
		"elapsed_ms": elapsedMS,
		"error":      errorText,
	}
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

// pythonStr mirrors Python str(v or "") for status values.
func pythonStr(value any) string {
	if value == nil {
		return ""
	}
	return fmt.Sprint(value)
}
