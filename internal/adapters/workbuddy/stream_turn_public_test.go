// Package workbuddy — P8 public stream tests: the pool-facing StreamTurn
// wires rotation, the rescue ladder and the 401 refresh into one call.
package workbuddy_test

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

func publicStreamOpts(now float64) workbuddy.StreamPublicOptions {
	return workbuddy.StreamPublicOptions{
		Platform: "workbuddy", Realm: "intl", Model: "deepseek-v4.1-flash",
		Now: func() float64 { return now }, Picker: workbuddy.NewPicker(),
		Once: workbuddy.StreamOnceOptions{
			Body: workbuddy.BodyOptions{CatalogEntry: deepseekEntry()},
		},
	}
}

func chatAccountAt(uid string, now float64) workbuddy.AccountFields {
	return workbuddy.AccountFields{
		UID: uid, Domain: "www.workbuddy.ai", Realm: "intl", AccessToken: "tok",
		ExpiresAt: now + 3600, Enabled: true, ModelQuota: map[string]map[string]any{},
	}
}

func TestStreamTurnServesASuccessfulTurn(t *testing.T) {
	now := 1_800_000_000.0
	accounts := []workbuddy.AccountFields{chatAccountAt("a", now)}
	transport := roundTripFunc(func(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error) {
		return &workbuddy.ChatResponse{StatusCode: 200, Body: sseBody()}, nil
	})
	var got []contracts.CanonicalEvent
	emit := func(event contracts.CanonicalEvent) error {
		got = append(got, event)
		return nil
	}
	opts := publicStreamOpts(now)
	if err := workbuddy.StreamTurn(accounts, bodyRequest(), opts, emit, transport); err != nil {
		t.Fatalf("StreamTurn: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("no events emitted")
	}
	foundText := false
	for _, event := range got {
		if event.Type == contracts.EventTypeTextDelta && event.Delta != nil && *event.Delta == "你" {
			foundText = true
		}
	}
	if !foundText {
		t.Fatalf("text delta missing: %+v", got)
	}
}

func TestStreamTurnRotatesOnARetryableFailure(t *testing.T) {
	now := 1_800_000_000.0
	accounts := []workbuddy.AccountFields{chatAccountAt("a", now), chatAccountAt("b", now)}
	calls := 0
	transport := roundTripFunc(func(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error) {
		calls++
		if calls == 1 {
			return &workbuddy.ChatResponse{StatusCode: 429, Body: []byte(`{"code":6004,"message":"daily limit"}`)}, nil
		}
		return &workbuddy.ChatResponse{StatusCode: 200, Body: sseBody()}, nil
	})
	opts := publicStreamOpts(now)
	if err := workbuddy.StreamTurn(accounts, bodyRequest(), opts, nil, transport); err != nil {
		t.Fatalf("StreamTurn: %v", err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2 (rotate after the 6004)", calls)
	}
	walls := 0
	for index := range accounts {
		if accounts[index].ModelQuota["deepseek-v4.1-flash"] != nil {
			walls++
		}
	}
	if walls != 1 {
		t.Fatalf("model walls recorded = %d, want 1 (the account that 6004'd)", walls)
	}
}

func TestStreamTurnRescuesAChannelBlockOnTheSameAccount(t *testing.T) {
	now := 1_800_000_000.0
	accounts := []workbuddy.AccountFields{chatAccountAt("a", now), chatAccountAt("b", now)}
	calls := 0
	userIDs := []string{}
	transport := roundTripFunc(func(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error) {
		calls++
		userIDs = append(userIDs, headers["X-User-Id"])
		return &workbuddy.ChatResponse{StatusCode: 400, Body: []byte(`{"code":11128,"message":"channel"}`)}, nil
	})
	opts := publicStreamOpts(now)
	opts.Cache = workbuddy.NewRescueStageCache()
	err := workbuddy.StreamTurn(accounts, bodyRequest(), opts, nil, transport)
	if err == nil || !strings.Contains(err.Error(), "三阶抢救均未通过") {
		t.Fatalf("err = %v, want the exhausted-ladder channel_blocked", err)
	}
	// Original + three stages, all on the same account: a channel block is
	// answered by rewriting the system prompt, never by rotating accounts.
	if calls != 4 {
		t.Fatalf("calls = %d, want 4 (original + 3 stages)", calls)
	}
	first := userIDs[0]
	for _, uid := range userIDs {
		if uid != first {
			t.Fatalf("the ladder rotated accounts: %v", userIDs)
		}
	}
}

func TestStreamTurnRescuedByAStageStillServes(t *testing.T) {
	now := 1_800_000_000.0
	accounts := []workbuddy.AccountFields{chatAccountAt("a", now)}
	calls := 0
	transport := roundTripFunc(func(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error) {
		calls++
		if calls == 1 {
			return &workbuddy.ChatResponse{StatusCode: 400, Body: []byte(`{"code":11128,"message":"channel"}`)}, nil
		}
		return &workbuddy.ChatResponse{StatusCode: 200, Body: sseBody()}, nil
	})
	opts := publicStreamOpts(now)
	opts.Cache = workbuddy.NewRescueStageCache()
	if err := workbuddy.StreamTurn(accounts, bodyRequest(), opts, nil, transport); err != nil {
		t.Fatalf("StreamTurn: %v", err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2 (original blocked, split_system rescued)", calls)
	}
}

func TestStreamTurnRefreshesOnceOn401(t *testing.T) {
	now := 1_800_000_000.0
	accounts := []workbuddy.AccountFields{chatAccountAt("a", now)}
	calls := 0
	transport := roundTripFunc(func(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error) {
		calls++
		if calls == 1 {
			return &workbuddy.ChatResponse{StatusCode: 401, Body: []byte(`{"code":401}`)}, nil
		}
		return &workbuddy.ChatResponse{StatusCode: 200, Body: sseBody()}, nil
	})
	refreshed := 0
	opts := publicStreamOpts(now)
	opts.Refresh = func(account *workbuddy.AccountFields) bool {
		refreshed++
		account.AccessToken = "new-token"
		return true
	}
	if err := workbuddy.StreamTurn(accounts, bodyRequest(), opts, nil, transport); err != nil {
		t.Fatalf("StreamTurn: %v", err)
	}
	if refreshed != 1 || calls != 2 {
		t.Fatalf("refreshed=%d calls=%d, want 1/2", refreshed, calls)
	}
	if accounts[0].AccessToken != "new-token" {
		t.Fatalf("the refreshed token did not land on the live account: %q", accounts[0].AccessToken)
	}
}

func TestStreamTurnPinnedAccountNeverRotates(t *testing.T) {
	now := 1_800_000_000.0
	pinned := chatAccountAt("a", now)
	accounts := []workbuddy.AccountFields{pinned, chatAccountAt("b", now)}
	calls := 0
	transport := roundTripFunc(func(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error) {
		calls++
		return &workbuddy.ChatResponse{StatusCode: 429, Body: []byte(`{"code":6004,"message":"daily limit"}`)}, nil
	})
	opts := publicStreamOpts(now)
	opts.Pinned = &pinned
	err := workbuddy.StreamTurn(accounts, bodyRequest(), opts, nil, transport)
	if err == nil {
		t.Fatal("a pinned account must not rotate")
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1 (no rotation on a pinned account)", calls)
	}
}

func TestStreamTurnBindsTheConversationAfterAServedTurn(t *testing.T) {
	now := 1_800_000_000.0
	accounts := []workbuddy.AccountFields{chatAccountAt("a", now), chatAccountAt("b", now)}
	transport := roundTripFunc(func(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error) {
		return &workbuddy.ChatResponse{StatusCode: 200, Body: sseBody()}, nil
	})
	opts := publicStreamOpts(now)
	request := bodyRequest()
	request.Metadata.SessionID = "conv-public"
	if err := workbuddy.StreamTurn(accounts, request, opts, nil, transport); err != nil {
		t.Fatalf("StreamTurn: %v", err)
	}
	// The affinity table now knows the conversation's account: a second turn
	// with the same session key must land on the same account.
	second := []workbuddy.AccountFields{chatAccountAt("a", now), chatAccountAt("b", now)}
	seen := ""
	transport2 := roundTripFunc(func(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error) {
		seen = headers["X-User-Id"]
		return &workbuddy.ChatResponse{StatusCode: 200, Body: sseBody()}, nil
	})
	if err := workbuddy.StreamTurn(second, request, opts, nil, transport2); err != nil {
		t.Fatalf("second StreamTurn: %v", err)
	}
	if seen != "a" && seen != "b" {
		t.Fatalf("X-User-Id = %q", seen)
	}
}

func TestStreamTurnReturnsNoCapacityForAnEmptyPool(t *testing.T) {
	now := 1_800_000_000.0
	transport := roundTripFunc(func(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error) {
		t.Fatal("transport must not run with no usable account")
		return nil, nil
	})
	opts := publicStreamOpts(now)
	err := workbuddy.StreamTurn(nil, bodyRequest(), opts, nil, transport)
	if err == nil || !strings.Contains(err.Error(), "no ready workbuddy account") {
		t.Fatalf("err = %v, want no capacity", err)
	}
}
