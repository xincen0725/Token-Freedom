// Package workbuddy — web activity for international accounts (legacy
// providers/workbuddy_activity.py).
//
// China accounts have a check-in endpoint; international accounts have no such
// thing — their daily activity is one conversation on the web app: create
// conversation -> read sandbox link/token -> drive one ACP turn -> wait for
// completed -> release the conversation. The web channel uses a browser
// identity (browser UA, Origin/Referer of the web app), not the desktop chat
// fingerprint.
package workbuddy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Web activity constants.
const (
	WebUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
		"(KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	ActivityDefaultPrompt = "Hi"
	// ActivityDefaultModel is the free tier (50M tokens/account/day); one
	// activity run is a single "Hi".
	ActivityDefaultModel      = "deepseek-v4.1-flash"
	ActivityDefaultTurnSecond = 120.0
	ActivityDefaultTimeout    = 30.0
)

// WebOrigin and WebConversationsURL are variables so tests can point them at a
// local server; production keeps the legacy constants.
var (
	WebOrigin           = "https://www.workbuddy.ai"
	WebConversationsURL = "https://www.workbuddy.ai/console/as/conversations/"
)

// ActivityAccount is the credential surface the web activity needs.
type ActivityAccount struct {
	UID         string
	AccessToken string
}

// WebHeaders rebuilds the browser identity: bearer + user id, no desktop
// fingerprint headers.
func WebHeaders(account ActivityAccount) map[string]string {
	return map[string]string{
		"Authorization": "Bearer " + account.AccessToken,
		"X-User-Id":     account.UID,
		"Content-Type":  "application/json",
		"Accept":        "application/json, text/plain, */*",
		"Origin":        WebOrigin,
		"Referer":       WebOrigin + "/app",
		"User-Agent":    WebUserAgent,
	}
}

func pythonQuote(value string) string {
	escaped := url.PathEscape(value)
	escaped = strings.ReplaceAll(escaped, "%2F", "/")
	return escaped
}

func conversationURL(conversation, suffix string) string {
	base := WebConversationsURL + pythonQuote(conversation)
	if suffix != "" {
		return base + "/" + suffix
	}
	return base
}

func timeoutOr(timeout float64) time.Duration {
	if timeout <= 0 {
		timeout = ActivityDefaultTimeout
	}
	return time.Duration(timeout * float64(time.Second))
}

func pyOrString(primary, fallback any) string {
	if pyTruthyAny(primary) {
		return pyStrAny(primary)
	}
	return pyStrAny(fallback)
}

func pyTruthyAny(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0
	case int:
		return typed != 0
	}
	return true
}

func pyStrAny(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case bool:
		if typed {
			return "True"
		}
		return "False"
	case float64:
		if typed == float64(int64(typed)) {
			return fmt.Sprintf("%d", int64(typed))
		}
		return fmt.Sprintf("%v", typed)
	}
	return fmt.Sprint(value)
}

// CreateConversation creates one web conversation, returning (id, failure).
// failure["limit"] means the account already holds the maximum number of live
// conversations (upstream caps it at 10).
func CreateConversation(account ActivityAccount, prompt, model string, timeout float64) (string, map[string]any) {
	if prompt == "" {
		prompt = ActivityDefaultPrompt
	}
	if model == "" {
		model = ActivityDefaultModel
	}
	body := map[string]any{
		"prompt":             prompt,
		"model":              model,
		"conversationOrigin": "workbuddy-app",
		"plugins": []any{
			map[string]any{"name": "weixinpay", "marketplace": "codebuddy-builtin"},
		},
	}
	raw, _ := json.Marshal(body)
	request, err := http.NewRequest("POST", WebConversationsURL, bytes.NewReader(raw))
	if err != nil {
		return "", map[string]any{"message": err.Error(), "retryable": true, "limit": false}
	}
	for key, value := range WebHeaders(account) {
		request.Header.Set(key, value)
	}
	client := &http.Client{Timeout: timeoutOr(timeout)}
	response, err := client.Do(request)
	if err != nil {
		return "", map[string]any{"message": err.Error(), "retryable": true, "limit": false}
	}
	defer response.Body.Close()
	responseBytes, readErr := io.ReadAll(response.Body)
	if readErr != nil {
		return "", map[string]any{"message": readErr.Error(), "retryable": true, "limit": false}
	}
	var payloadAny any
	if err := json.Unmarshal(responseBytes, &payloadAny); err != nil {
		// Legacy ValueError is caught with HTTPError; message is str(exc).
		return "", map[string]any{"message": err.Error(), "retryable": true, "limit": false}
	}
	payload, ok := payloadAny.(map[string]any)
	if !ok {
		return "", map[string]any{"message": "建会话返回非 JSON", "retryable": true, "limit": false}
	}
	data, _ := payload["data"].(map[string]any)
	idValue := ""
	if data != nil {
		idValue = pyOrString(data["id"], nil)
		if idValue == "" {
			idValue = pyOrString(data["conversationId"], nil)
		}
		if idValue == "" {
			idValue = pyOrString(data["conversation_id"], nil)
		}
	}
	if idValue == "" {
		code := payload["code"]
		message := pyOrString(payload["msg"], "建会话失败")
		return "", map[string]any{
			"message":   message,
			"retryable": false,
			"limit":     pyStrAny(code) == "10105" || strings.Contains(message, "上限"),
		}
	}
	return idValue, nil
}

// ReadSession reads the sandbox link/token for a conversation.
func ReadSession(account ActivityAccount, conversation string, timeout float64) map[string]any {
	request, err := http.NewRequest("GET", conversationURL(conversation, "session"), nil)
	if err != nil {
		return map[string]any{}
	}
	for key, value := range WebHeaders(account) {
		request.Header.Set(key, value)
	}
	response, err := (&http.Client{Timeout: timeoutOr(timeout)}).Do(request)
	if err != nil {
		return map[string]any{}
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return map[string]any{}
	}
	var payloadAny any
	if err := json.Unmarshal(raw, &payloadAny); err != nil {
		return map[string]any{}
	}
	payload, ok := payloadAny.(map[string]any)
	if !ok {
		return map[string]any{}
	}
	if data, ok := payload["data"].(map[string]any); ok {
		return data
	}
	return map[string]any{}
}

// ConversationStatus reads the console-side conversation status.
func ConversationStatus(account ActivityAccount, conversation string, timeout float64) string {
	request, err := http.NewRequest("GET", conversationURL(conversation, ""), nil)
	if err != nil {
		return ""
	}
	for key, value := range WebHeaders(account) {
		request.Header.Set(key, value)
	}
	response, err := (&http.Client{Timeout: timeoutOr(timeout)}).Do(request)
	if err != nil {
		return ""
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return ""
	}
	var payloadAny any
	if err := json.Unmarshal(raw, &payloadAny); err != nil {
		return ""
	}
	payload, ok := payloadAny.(map[string]any)
	if !ok {
		return ""
	}
	data, _ := payload["data"].(map[string]any)
	if data == nil {
		return ""
	}
	return pyOrString(data["status"], nil)
}

// Release ends a conversation so its live slot is freed: stop alone frees the
// slot; delete also removes it from web history.
func Release(account ActivityAccount, conversation string, deleteConversation bool, timeout float64) bool {
	if conversation == "" {
		return false
	}
	call := func(action string) bool {
		request, err := http.NewRequest("POST", conversationURL(conversation, action), bytes.NewReader([]byte("{}")))
		if err != nil {
			return false
		}
		for key, value := range WebHeaders(account) {
			request.Header.Set(key, value)
		}
		response, err := (&http.Client{Timeout: timeoutOr(timeout)}).Do(request)
		if err != nil {
			return false
		}
		_, _ = io.Copy(io.Discard, response.Body)
		response.Body.Close()
		return response.StatusCode < 400
	}
	stopped := call("stop")
	if deleteConversation {
		deleted := call("delete")
		return deleted || stopped
	}
	return stopped
}

// DailyActivity runs one web activity turn for one account start to finish.
// Returns the run's own evidence: status, event/chunk counts, elapsed.
func DailyActivity(account ActivityAccount, prompt, model string, waitSeconds float64) map[string]any {
	if prompt == "" {
		prompt = ActivityDefaultPrompt
	}
	if model == "" {
		model = ActivityDefaultModel
	}
	if waitSeconds <= 0 {
		waitSeconds = ActivityDefaultTurnSecond
	}
	started := time.Now()
	conversation, failure := CreateConversation(account, prompt, model, ActivityDefaultTimeout)
	if failure != nil {
		message, _ := failure["message"].(string)
		if message == "" {
			message = "建会话失败"
		}
		retryable, _ := failure["retryable"].(bool)
		limit, _ := failure["limit"].(bool)
		return map[string]any{
			"ok": false, "phase": "create", "error": message,
			"retryable": retryable, "limit": limit,
			"elapsed_ms": int(time.Since(started).Seconds() * 1000),
		}
	}
	keep := false
	defer func() {
		Release(account, conversation, !keep, ActivityDefaultTimeout)
	}()

	session := ReadSession(account, conversation, ActivityDefaultTimeout)
	link := pyOrString(session["link"], nil)
	if link == "" {
		link = pyOrString(session["endpoint"], nil)
	}
	token := pyOrString(session["token"], nil)
	sessionID := pyOrString(session["sessionId"], nil)
	if sessionID == "" {
		sessionID = pyOrString(session["session_id"], nil)
	}
	if sessionID == "" {
		sessionID = conversation
	}
	cwd := pyOrString(session["cwd"], nil)
	if cwd == "" {
		cwd = "/workspace"
	}
	if link == "" || token == "" {
		return map[string]any{
			"ok": false, "phase": "session", "conversation": conversation,
			"error": "沙箱未就绪（没有 link/token）", "retryable": true,
			"elapsed_ms": int(time.Since(started).Seconds() * 1000),
		}
	}
	result := RunAcpTurn(
		link, token, sessionID, cwd, prompt, WebUserAgent,
		func() any { return ConversationStatus(account, conversation, ActivityDefaultTimeout) },
		waitSeconds, 3.0, model, nil,
	)
	result["conversation"] = conversation
	result["model"] = model
	result["phase"] = "turn"
	result["elapsed_ms"] = int(time.Since(started).Seconds() * 1000)
	ok, _ := result["ok"].(bool)
	keep = ok
	if keep {
		result["message"] = fmt.Sprintf("网页活跃跑完（%s）：%v 段输出，%v ms",
			model, result["chunks"], result["elapsed_ms"])
	}
	return result
}
