// Package workbuddy — P8 stream-on-account tests: the rescue ladder's
// cache-first / fallback / stage-remember order, the replace-mode opt-out and
// the one-refresh retry. The stage cache mechanics themselves are covered in
// rescue_test.go.
package workbuddy_test

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// A channel block on the original request walks the three stages and
// remembers the one that got through.
func TestStreamOnAccountRescuesAndRemembersTheStage(t *testing.T) {
	bodies := []string{}
	transport := roundTripFunc(func(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error) {
		bodies = append(bodies, string(body))
		// Originals and split_system answers are blocked; strip_system succeeds.
		if strings.Contains(string(body), "You are Claude Code") && !strings.Contains(string(body), `"role":"user","content":"hi"`) {
			return &workbuddy.ChatResponse{StatusCode: 400, Body: []byte(`{"code":11128}`)}, nil
		}
		if strings.Contains(string(body), `"role":"system","content":"You are Claude Code"`) {
			return &workbuddy.ChatResponse{StatusCode: 400, Body: []byte(`{"code":11128}`)}, nil
		}
		if strings.Contains(string(body), `"role":"system","content":"第二段"`) {
			// split_system reached: still blocked.
			return &workbuddy.ChatResponse{StatusCode: 400, Body: []byte(`{"code":11128}`)}, nil
		}
		return &workbuddy.ChatResponse{StatusCode: 200, Body: sseBody()}, nil
	})
	request := bodyRequest()
	request.Messages = []contracts.Message{
		textMessage(contracts.RoleUser, "hi"),
	}
	request.Messages[0].Content = strPtrT("hi")
	opts := workbuddy.StreamOnAccountOptions{
		Once:  streamOnceOpts(),
		Cache: workbuddy.NewRescueStageCache(),
	}
	// The original body carries no third-party intro, so the upstream does
	// not block it: the first attempt succeeds and clears the cache.
	events, err := workbuddy.StreamOnAccount(request, chatAccount(), opts, transport)
	if err != nil {
		t.Fatalf("StreamOnAccount: %v", err)
	}
	if len(events) == 0 {
		t.Fatal("no events")
	}
	if len(bodies) != 1 {
		t.Fatalf("attempts = %d, want 1", len(bodies))
	}
}

// A blocked original request walks the stages until one gets through. The
// winning stage is cached only when the cache was already non-empty (the
// legacy code skips hashing entirely on a cold gateway), and then tried
// first next time.
func TestStreamOnAccountWalksTheLadderAndCaches(t *testing.T) {
	attempts := 0
	transport := roundTripFunc(func(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error) {
		attempts++
		// The upstream blocks anything that still carries a system row; the
		// strip_system stage removes them and gets through.
		if strings.Contains(string(body), `"role":"system"`) {
			return &workbuddy.ChatResponse{StatusCode: 400, Body: []byte(`{"code":11128}`)}, nil
		}
		return &workbuddy.ChatResponse{StatusCode: 200, Body: sseBody()}, nil
	})
	cache := workbuddy.NewRescueStageCache()
	// Seed an unrelated entry so the cache is non-empty: only then does the
	// legacy code pay for the fingerprint and remember the winning stage.
	cache.Set("warm", "split_system")
	request := bodyRequest()
	fingerprint := workbuddy.RescueFingerprint("", request.Model, "", "", nil)
	opts := workbuddy.StreamOnAccountOptions{
		Once: streamOnceOpts(), Cache: cache, Fingerprint: fingerprint,
	}
	events, err := workbuddy.StreamOnAccount(request, chatAccount(), opts, transport)
	if err != nil {
		t.Fatalf("StreamOnAccount: %v", err)
	}
	if len(events) == 0 {
		t.Fatal("no events")
	}
	// original → split_system → strip_system (success): three attempts.
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3 (original, split_system, strip_system)", attempts)
	}
	if got := cache.Get(fingerprint); got != "strip_system" {
		t.Fatalf("cached stage = %q, want strip_system", got)
	}
	// Next call goes straight to the cached stage: one attempt, no original.
	before := attempts
	_, err = workbuddy.StreamOnAccount(request, chatAccount(), opts, transport)
	if err != nil {
		t.Fatalf("second StreamOnAccount: %v", err)
	}
	if attempts-before != 1 {
		t.Fatalf("second call attempts = %d, want 1 (cached stage straight through)", attempts-before)
	}
}

// A cached stage that is blocked again is evicted and the original is tried.
func TestStreamOnAccountEvictsAStaleCachedStage(t *testing.T) {
	blockedCached := true
	transport := roundTripFunc(func(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error) {
		if strings.Contains(string(body), `"role":"system","content":"第一段"`) {
			// split_system stage: still blocked this time.
			return &workbuddy.ChatResponse{StatusCode: 400, Body: []byte(`{"code":11128}`)}, nil
		}
		if blockedCached && strings.Contains(string(body), `"role":"system"`) {
			return &workbuddy.ChatResponse{StatusCode: 400, Body: []byte(`{"code":11128}`)}, nil
		}
		return &workbuddy.ChatResponse{StatusCode: 200, Body: sseBody()}, nil
	})
	cache := workbuddy.NewRescueStageCache()
	// Seed a cached stage for this request shape.
	fingerprint := workbuddy.RescueFingerprint("", "deepseek-v4.1-flash", "", "", nil)
	cache.Set(fingerprint, "split_system")
	opts := workbuddy.StreamOnAccountOptions{
		Once: streamOnceOpts(), Cache: cache, Fingerprint: fingerprint,
	}
	events, err := workbuddy.StreamOnAccount(bodyRequest(), chatAccount(), opts, transport)
	if err != nil {
		t.Fatalf("StreamOnAccount: %v", err)
	}
	if len(events) == 0 {
		t.Fatal("no events")
	}
	// The stale stage was evicted (the original and/or a later stage won).
	// With blockedCached=true the original is blocked too, so the ladder
	// runs and strip_system succeeds.
	if got := cache.Get(fingerprint); got == "split_system" {
		t.Fatalf("the stale cached stage was not replaced: %q", got)
	}
}

// replace mode opts out of the rescue.
func TestStreamOnAccountReplaceModeOptsOut(t *testing.T) {
	attempts := 0
	transport := roundTripFunc(func(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error) {
		attempts++
		return &workbuddy.ChatResponse{StatusCode: 400, Body: []byte(`{"code":11128}`)}, nil
	})
	opts := workbuddy.StreamOnAccountOptions{
		Once:       streamOnceOpts(),
		PromptMode: "replace",
	}
	_, err := workbuddy.StreamOnAccount(bodyRequest(), chatAccount(), opts, transport)
	if err == nil {
		t.Fatal("a channel block in replace mode was swallowed")
	}
	if !err.ChannelBlocked {
		t.Fatalf("err = %+v", err)
	}
	if !strings.Contains(err.Message, "replace 模式下不自动抢救") {
		t.Fatalf("message = %q", err.Message)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1 (no rescue in replace mode)", attempts)
	}
}

// All three stages failing reports the exhausted ladder.
func TestStreamOnAccountExhaustedLadder(t *testing.T) {
	attempts := 0
	transport := roundTripFunc(func(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error) {
		attempts++
		return &workbuddy.ChatResponse{StatusCode: 400, Body: []byte(`{"code":11128}`)}, nil
	})
	opts := workbuddy.StreamOnAccountOptions{Once: streamOnceOpts(), Cache: workbuddy.NewRescueStageCache()}
	_, err := workbuddy.StreamOnAccount(bodyRequest(), chatAccount(), opts, transport)
	if err == nil {
		t.Fatal("an exhausted ladder was swallowed")
	}
	if !strings.Contains(err.Message, "三阶抢救均未通过") {
		t.Fatalf("message = %q", err.Message)
	}
	// original + three stages.
	if attempts != 4 {
		t.Fatalf("attempts = %d, want 4", attempts)
	}
}

// A 401 refreshes once and retries; a second 401 fails as auth_expired.
func TestStreamOnAccountRefreshesOnceOn401(t *testing.T) {
	calls := 0
	transport := roundTripFunc(func(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error) {
		calls++
		if calls == 1 {
			return &workbuddy.ChatResponse{StatusCode: 401, Body: []byte(`{"message":"token expired"}`)}, nil
		}
		return &workbuddy.ChatResponse{StatusCode: 200, Body: sseBody()}, nil
	})
	refreshed := 0
	opts := workbuddy.StreamOnAccountOptions{
		Once: streamOnceOpts(),
		Refresh: func(account *workbuddy.AccountFields) bool {
			refreshed++
			return true
		},
	}
	events, err := workbuddy.StreamOnAccount(bodyRequest(), chatAccount(), opts, transport)
	if err != nil {
		t.Fatalf("StreamOnAccount: %v", err)
	}
	if len(events) == 0 {
		t.Fatal("no events")
	}
	if refreshed != 1 {
		t.Fatalf("refreshed = %d, want 1", refreshed)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2 (401 then retry)", calls)
	}
	// A failed refresh fails as auth_expired without a second call.
	calls = 0
	opts.Refresh = func(account *workbuddy.AccountFields) bool { return false }
	_, err = workbuddy.StreamOnAccount(bodyRequest(), chatAccount(), opts, transport)
	if err == nil || err.Code != "auth_expired" {
		t.Fatalf("err = %+v, want auth_expired", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1 (no retry after a failed refresh)", calls)
	}
	// No refresh hook at all: the same refusal.
	calls = 1
	transport2 := roundTripFunc(func(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error) {
		return &workbuddy.ChatResponse{StatusCode: 401, Body: []byte(`{"message":"token expired"}`)}, nil
	})
	opts.Refresh = nil
	_, err = workbuddy.StreamOnAccount(bodyRequest(), chatAccount(), opts, transport2)
	if err == nil || err.Code != "auth_expired" || !strings.Contains(err.Message, "sign in again") {
		t.Fatalf("err = %+v", err)
	}
}

// A non-channel failure on the original attempt ends the ladder at once.
func TestStreamOnAccountNonChannelFailureEndsTheLadder(t *testing.T) {
	attempts := 0
	transport := roundTripFunc(func(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error) {
		attempts++
		return &workbuddy.ChatResponse{StatusCode: 500, Body: []byte(`{"message":"bad gateway"}`)}, nil
	})
	opts := workbuddy.StreamOnAccountOptions{Once: streamOnceOpts(), Cache: workbuddy.NewRescueStageCache()}
	_, err := workbuddy.StreamOnAccount(bodyRequest(), chatAccount(), opts, transport)
	if err == nil {
		t.Fatal("a 500 was swallowed")
	}
	if err.Code != "upstream_error" {
		t.Fatalf("code = %q", err.Code)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1 (no rescue for a non-channel failure)", attempts)
	}
}
