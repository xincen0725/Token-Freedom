package codearts_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/codearts"
	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/guards"
)

// creditPayload builds the vendor's JSON body shapes the oracle was fed.
func creditPayload(fields ...string) map[string]any {
	out := map[string]any{}
	for index := 0; index+1 < len(fields); index += 2 {
		out[fields[index]] = fields[index+1]
	}
	return out
}

// legacyCreditCases is the oracle table captured from classify_error on the
// legacy source: payload, expected message, expected length in runes.
var legacyCreditCases = []struct {
	name    string
	status  int
	payload any
	message string
}{
	{"TM.00001050 error_code", 400, creditPayload("error_code", "TM.00001050", "error_msg", "credits exhausted"),
		"CodeArts 积分已耗尽：TM.00001050: credits exhausted"},
	{"积分不足", 400, creditPayload("message", "积分不足"), "CodeArts 积分已耗尽：积分不足"},
	{"积分已耗尽，请充值", 400, creditPayload("message", "积分已耗尽，请充值"), "CodeArts 积分已耗尽：积分已耗尽，请充值"},
	{"insufficient credits", 400, creditPayload("message", "insufficient credits"), "CodeArts 积分已耗尽：insufficient credits"},
	{"CREDIT_EXHAUSTED keeps case", 400, creditPayload("message", "CREDIT_EXHAUSTED"), "CodeArts 积分已耗尽：CREDIT_EXHAUSTED"},
	{"402 spends too", 402, creditPayload("message", "积分已耗尽"), "CodeArts 积分已耗尽：积分已耗尽"},
}

// TestCreditMarkersAreClassifiedAsTheCreditWall pins the legacy classify_error
// credit branch: a spent balance arrives as HTTP 400/402 and must leave the
// classifier as the adapter-layer RateLimited 429 credit_exhausted with
// Retry-After 600, not as an invalid request.
func TestCreditMarkersAreClassifiedAsTheCreditWall(t *testing.T) {
	for _, tc := range legacyCreditCases {
		t.Run(tc.name, func(t *testing.T) {
			failure := codearts.ClassifyError(tc.status, tc.payload)
			if failure.Kind != "rate_limited" || failure.Code != "credit_exhausted" || failure.StatusCode != 429 || failure.ErrorType != "rate_limit_error" {
				t.Fatalf("classified %s/%s/%d/%s, want rate_limited/credit_exhausted/429/rate_limit_error", failure.Kind, failure.Code, failure.StatusCode, failure.ErrorType)
			}
			if failure.Message != tc.message {
				t.Fatalf("message = %q, want %q", failure.Message, tc.message)
			}
			if failure.RetryAfter != 600.0 || failure.Headers["Retry-After"] != "600" {
				t.Fatalf("RetryAfter=%v headers=%v, want 600 / Retry-After: 600", failure.RetryAfter, failure.Headers)
			}
			if len(failure.Headers) != 1 {
				t.Fatalf("only Retry-After is attached: %v", failure.Headers)
			}
		})
	}
}

// TestEveryCreditMarkerMatchesRegardlessOfCase feeds each marker as the
// message and as an error_code, lower- and upper-cased where letters exist.
func TestEveryCreditMarkerMatchesRegardlessOfCase(t *testing.T) {
	for _, marker := range codearts.CreditExhaustedMarkers {
		for _, variant := range []string{marker, strings.ToUpper(marker)} {
			if !codearts.IsCreditExhausted(variant) {
				t.Errorf("marker %q must match %q", marker, variant)
			}
			failure := codearts.ClassifyError(400, map[string]any{"error_code": variant})
			if failure.Code != "credit_exhausted" {
				t.Errorf("error_code %q classified as %s", variant, failure.Code)
			}
		}
	}
	for _, plain := range []string{"", "model not found", "InvalidParameter: model not found", "InvalidParameter: model not found"} {
		if codearts.IsCreditExhausted(plain) {
			t.Errorf("%q must not read as a credit wall", plain)
		}
	}
}

// TestCreditClassificationTruncatesToTwoHundredRunes mirrors the oracle's
// 250-x message: prefix 15 runes + first 200 runes of "TM.00001050: xxx…".
func TestCreditClassificationTruncatesToTwoHundredRunes(t *testing.T) {
	failure := codearts.ClassifyError(400, creditPayload("error_code", "TM.00001050", "error_msg", strings.Repeat("x", 250)))
	if want := "CodeArts 积分已耗尽：" + "TM.00001050: " + strings.Repeat("x", 187); failure.Message != want {
		t.Fatalf("message length %d, want %d: %q", len([]rune(failure.Message)), len([]rune(want)), failure.Message)
	}
	if len([]rune(failure.Message)) != 15+200 {
		t.Fatalf("truncated message length = %d, want 215", len([]rune(failure.Message)))
	}
}

// TestCreditBranchKeepsTheEarlierClassifierPrecedence locks the switch order:
// pool busy, forbidden, credential codes, client codes and plain rate limits
// all win over a credit marker riding in the same message.
func TestCreditBranchKeepsTheEarlierClassifierPrecedence(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		payload    map[string]any
		wantKind   string
		wantCode   string
		wantStatus int
		wantHeader string
	}{
		{"pool busy wins", 400, creditPayload("error_code", "TM.00001041", "error_msg", "积分不足"), "pool_busy", "pool_busy", 429, "5"},
		{"forbidden wins", 400, creditPayload("error_code", "TM.00001005", "error_msg", "积分不足"), "forbidden", "forbidden", 403, ""},
		{"credential code wins", 401, creditPayload("error_code", "APIG.0301", "error_msg", "积分不足"), "unauthorized", "invalid_api_key", 401, ""},
		{"client code wins", 400, creditPayload("error_code", "InferHub.001001005.400", "error_msg", "积分不足"), "invalid_request", "invalid_request", 400, ""},
		{"plain 429 stays rate_limited", 429, creditPayload("error_code", "X.429", "error_msg", "too many"), "rate_limited", "rate_limited", 429, ""},
		{"plain 400 stays invalid_request", 400, creditPayload("error_msg", "InvalidParameter model not found"), "invalid_request", "invalid_request", 400, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			failure := codearts.ClassifyError(tc.status, tc.payload)
			if failure.Kind != tc.wantKind || failure.Code != tc.wantCode || failure.StatusCode != tc.wantStatus {
				t.Fatalf("got %s/%s/%d, want %s/%s/%d", failure.Kind, failure.Code, failure.StatusCode, tc.wantKind, tc.wantCode, tc.wantStatus)
			}
			if tc.wantHeader == "" {
				if _, present := failure.Headers["Retry-After"]; present {
					t.Fatalf("unexpected Retry-After: %v", failure.Headers)
				}
				return
			}
			if failure.Headers["Retry-After"] != tc.wantHeader {
				t.Fatalf("Retry-After = %q, want %q", failure.Headers["Retry-After"], tc.wantHeader)
			}
		})
	}
	// The exact legacy pool-busy and forbidden texts with a credit marker.
	if got := codearts.ClassifyError(400, creditPayload("error_code", "TM.00001041", "error_msg", "积分不足")).Message; got != "CodeArts 并发会话已满（每账号 3 个）：积分不足" {
		t.Fatalf("pool busy message = %q", got)
	}
	if got := codearts.ClassifyError(400, creditPayload("error_code", "TM.00001005", "error_msg", "积分不足")).Message; got != "CodeArts 账号无权访问该功能（未购买套餐）：积分不足" {
		t.Fatalf("forbidden message = %q", got)
	}
	if got := codearts.ClassifyError(400, creditPayload("error_code", "InferHub.001001005.400", "error_msg", "积分不足")).Message; !strings.Contains(got, "InferHub.001001005.400: 积分不足") {
		t.Fatalf("client-code message = %q", got)
	}
}

// sseCreditFrame is the in-band credit error frame the vendor emits with
// HTTP 200 followed by the terminator.
const sseCreditFrame = "data: {\"error_code\":\"TM.00001050\",\"error_msg\":\"credits exhausted\"}\n\ndata: [DONE]\n\n"

// TestAnInBandCreditFrameIsRetryableButNeverParksOrRotates pins the SSE
// split: the frame is a yielded ERROR event carrying the raw code/message and
// retryable=true (ClassifyError now says RateLimited), yet a 200 turn never
// raises the HTTP classifier error, so the dispatcher neither parks nor
// rotates and the streak stays zero.
func TestAnInBandCreditFrameIsRetryableButNeverParksOrRotates(t *testing.T) {
	events := codearts.EventsFromSSE("data: {\"error_code\":\"TM.00001050\",\"error_msg\":\"credits exhausted\"}")
	if len(events) != 2 {
		t.Fatalf("events = %+v, want ERROR + DONE", events)
	}
	frame := events[0]
	if frame.Type != contracts.EventTypeError || frame.Error == nil {
		t.Fatalf("first event = %+v", frame)
	}
	if frame.Error.Code != "TM.00001050" || frame.Error.Message != "credits exhausted" || !frame.Error.Retryable {
		t.Fatalf("error frame = code %q message %q retryable %v", frame.Error.Code, frame.Error.Message, frame.Error.Retryable)
	}
	if events[1].Type != contracts.EventTypeDone || events[1].FinishReason != "error" {
		t.Fatalf("terminator = %+v, want DONE error", events[1])
	}

	upstream := &accountScript{replies: map[string][]*zcode.Response{
		"AKA": {{StatusCode: 200, Body: []byte(sseCreditFrame)}},
	}}
	dispatcher, path, _ := newCreditDispatcher(t, upstream, []*codearts.Account{
		renewableAccount("a", "AKA"), renewableAccount("b", "AKB"),
	}, nil)
	dispatcher.Persist = func(account *codearts.Account) { _ = codearts.PersistAccount(path, account) }

	var emitted []contracts.CanonicalEvent
	err := dispatcher.Stream(codeartsChatRequest(), func(event contracts.CanonicalEvent) error {
		emitted = append(emitted, event)
		return nil
	})
	if err != nil {
		t.Fatalf("in-band credit frame must not raise: %v", err)
	}
	if len(emitted) == 0 || emitted[0].Type != contracts.EventTypeError || emitted[0].Error == nil || emitted[0].Error.Code != "TM.00001050" || !emitted[0].Error.Retryable {
		t.Fatalf("emitted = %+v", emitted)
	}
	if calls := upstream.counts()["AKA"]; calls != 1 {
		t.Fatalf("in-band frame must not rotate to a sibling: AKA calls = %d", calls)
	}
	if calls := upstream.counts()["AKB"]; calls != 0 {
		t.Fatalf("sibling B must not be contacted: %d", calls)
	}
	row := rowOnDisk(t, path, "a")
	if row.CreditExhaustedStreak != 0 || row.CreditCoolUntil != 0 {
		t.Fatalf("in-band frame must not park: streak=%d cool=%v", row.CreditExhaustedStreak, row.CreditCoolUntil)
	}
}

// TestTheCreditLadderDoublesFromTenMinutesToAnHour pins _note_credit_exhausted:
// streak 1..6 -> 600, 1200, 2400, 3600, 3600, 3600, 3600 s; streak never
// exceeds CreditStreakCap=6, and a negative stored streak is clamped to 0.
func TestTheCreditLadderDoublesFromTenMinutesToAnHour(t *testing.T) {
	now := 1800000000.0
	dispatcher, path, _ := newCreditDispatcher(t, &accountScript{}, []*codearts.Account{renewableAccount("a", "AKA")}, nil)
	dispatcher.Now = func() float64 { return now }
	dispatcher.Persist = func(account *codearts.Account) { _ = codearts.PersistAccount(path, account) }
	target := dispatcher.Accounts()[0]

	wantCooldowns := []float64{600, 1200, 2400, 3600, 3600, 3600, 3600}
	for index, want := range wantCooldowns {
		until := dispatcher.NoteCreditExhausted(target)
		if until != now+want {
			t.Fatalf("park %d: until = %v, want %v (cooldown %.0f)", index+1, until, now+want, want)
		}
		row := rowOnDisk(t, path, "a")
		wantStreak := index + 1
		if wantStreak > codearts.CreditStreakCap {
			wantStreak = codearts.CreditStreakCap
		}
		if target.CreditStreak != wantStreak || row.CreditExhaustedStreak != wantStreak {
			t.Fatalf("park %d: streak mem=%d disk=%d, want %d", index+1, target.CreditStreak, row.CreditExhaustedStreak, wantStreak)
		}
		if row.CreditCoolUntil != until {
			t.Fatalf("park %d: disk cool = %v, want %v", index+1, row.CreditCoolUntil, until)
		}
	}
	// Negative stored streak is clamped before incrementing.
	target.CreditStreak = -5
	dispatcher.NoteCreditExhausted(target)
	if target.CreditStreak != 1 || target.CreditCoolUntil != now+600 {
		t.Fatalf("negative streak: got %d / %v, want 1 / %v", target.CreditStreak, target.CreditCoolUntil, now+600)
	}
}

// TestClearZeroesBothFieldsOnlyWhenNonZero pins _clear_credit_streak: a
// served turn resets streak and park (persisting), an already-clean account
// is not rewritten.
func TestClearZeroesBothFieldsOnlyWhenNonZero(t *testing.T) {
	now := 1800000000.0
	dispatcher, path, _ := newCreditDispatcher(t, &accountScript{}, []*codearts.Account{renewableAccount("a", "AKA")}, nil)
	dispatcher.Now = func() float64 { return now }
	writes := 0
	dispatcher.Persist = func(account *codearts.Account) {
		writes++
		_ = codearts.PersistAccount(path, account)
	}
	target := dispatcher.Accounts()[0]
	dispatcher.ClearCreditStreak(target)
	if writes != 0 {
		t.Fatalf("a clean account must not be persisted on clear: writes=%d", writes)
	}
	dispatcher.NoteCreditExhausted(target)
	dispatcher.NoteCreditExhausted(target)
	if writes != 2 {
		t.Fatalf("two parks must persist twice: %d", writes)
	}
	if target.CreditStreak != 2 || target.CreditCoolUntil != now+1200 {
		t.Fatalf("after two parks: %d / %v", target.CreditStreak, target.CreditCoolUntil)
	}
	dispatcher.ClearCreditStreak(target)
	if target.CreditStreak != 0 || target.CreditCoolUntil != 0 {
		t.Fatalf("clear left %d / %v", target.CreditStreak, target.CreditCoolUntil)
	}
	row := rowOnDisk(t, path, "a")
	if row.CreditExhaustedStreak != 0 || row.CreditCoolUntil != 0 {
		t.Fatalf("clear not persisted: %+v", row)
	}
	if writes != 3 {
		t.Fatalf("clear must persist once: writes=%d", writes)
	}
	dispatcher.ClearCreditStreak(target)
	if writes != 3 {
		t.Fatalf("second clear on a clean account must not persist: writes=%d", writes)
	}
}

// credentialRow is the on-disk shape legacy save_accounts writes.
type credentialRow struct {
	CreditExhaustedStreak int     `json:"credit_exhausted_streak"`
	CreditCoolUntil       float64 `json:"credit_cool_until"`
	AccessKey             string  `json:"access_key"`
	RefreshToken          string  `json:"refresh_token"`
}

// rowOnDisk reads one account row straight from the state file.
func rowOnDisk(t *testing.T, path, accountID string) credentialRow {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read state %s: %v", path, err)
	}
	var doc struct {
		Accounts []map[string]any `json:"accounts"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("state is not JSON: %v (%s)", err, raw)
	}
	for _, row := range doc.Accounts {
		if row["account_id"] == accountID {
			decoded, _ := json.Marshal(row)
			var out credentialRow
			if err := json.Unmarshal(decoded, &out); err != nil {
				t.Fatalf("row decode: %v", err)
			}
			return out
		}
	}
	t.Fatalf("account %s not found in %s", accountID, raw)
	return credentialRow{}
}

// TestCreditFieldsRoundTripThroughTheStateFile covers legacy
// test_a_credit_park_survives_save_and_load: cool and streak=3 survive a
// write/read cycle; rows without the fields (older state) read as zero.
func TestCreditFieldsRoundTripThroughTheStateFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	soon := 4102444800.0
	rows := []*codearts.Account{
		renewableAccount("a", "AKA"),
		renewableAccount("b", "AKB"),
	}
	rows[0].CreditCoolUntil = soon
	rows[0].CreditStreak = 3
	rows[1].Enabled = true
	rows[1].RefreshToken = ""
	rows[1].HasDpop = false
	if err := codearts.SaveState(path, rows); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	for _, needle := range []string{`"credit_cool_until": 4102444800`, `"credit_exhausted_streak": 3`, `"platform": "codearts"`} {
		if !strings.Contains(string(raw), needle) {
			t.Fatalf("state file missing %s:\n%s", needle, raw)
		}
	}
	loaded := codearts.LoadState(path)
	if len(loaded) != 2 || loaded[0].CreditCoolUntil != soon || loaded[0].CreditStreak != 3 {
		t.Fatalf("round trip lost the park: %+v", loaded[0])
	}
	if loaded[1].CreditCoolUntil != 0 || loaded[1].CreditStreak != 0 {
		t.Fatalf("unset fields must read as zero: %+v", loaded[1])
	}
	// Old file, no credit keys at all (plus string-encoded numbers and None).
	legacy := `{"platform":"codearts","accounts":[` +
		`{"account_id":"old","access_key":"AK","secret_key":"SK","security_token":"ST","enabled":true},` +
		`{"account_id":"text","credit_cool_until":"4102444800.5","credit_exhausted_streak":"3"},` +
		`{"account_id":"nulls","credit_cool_until":null,"credit_exhausted_streak":null}]}`
	oldPath := filepath.Join(dir, "old.json")
	if err := os.WriteFile(oldPath, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	old := codearts.LoadState(oldPath)
	if len(old) != 3 {
		t.Fatalf("old state rows = %d", len(old))
	}
	if old[0].CreditCoolUntil != 0 || old[0].CreditStreak != 0 {
		t.Fatalf("old row must read as zero park: %+v", old[0])
	}
	if old[1].CreditCoolUntil != 4102444800.5 || old[1].CreditStreak != 3 {
		t.Fatalf("string numbers must be tolerated: %+v", old[1])
	}
	if old[2].CreditCoolUntil != 0 || old[2].CreditStreak != 0 {
		t.Fatalf("nulls must read as zero: %+v", old[2])
	}
}

// TestPersistAccountKeepsSiblingsAndTheirCreditStamps: parking one row
// upserts only that row; a sibling's park and streak stay on disk.
func TestPersistAccountKeepsSiblingsAndTheirCreditStamps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	a, b := renewableAccount("a", "AKA"), renewableAccount("b", "AKB")
	if err := codearts.SaveState(path, []*codearts.Account{a, b}); err != nil {
		t.Fatal(err)
	}
	b.CreditCoolUntil = 1800000900
	b.CreditStreak = 4
	if err := codearts.PersistAccount(path, b); err != nil {
		t.Fatal(err)
	}
	a.CreditCoolUntil = 1800000600
	a.CreditStreak = 1
	if err := codearts.PersistAccount(path, a); err != nil {
		t.Fatal(err)
	}
	loaded := codearts.LoadState(path)
	if len(loaded) != 2 {
		t.Fatalf("rows = %d, want 2", len(loaded))
	}
	if loaded[0].AccountID != "a" || loaded[0].CreditStreak != 1 || loaded[0].CreditCoolUntil != 1800000600 {
		t.Fatalf("row a: %+v", loaded[0])
	}
	if loaded[1].AccountID != "b" || loaded[1].CreditStreak != 4 || loaded[1].CreditCoolUntil != 1800000900 {
		t.Fatalf("row b was clobbered: %+v", loaded[1])
	}
}

// TestAutomaticRenewalPersistKeepsTheCreditPark is the critical regression:
// a renewal writes the whole row through RowFromAccount; the credit stamp
// must be carried across, not reset to the zeros the old code wrote.
func TestAutomaticRenewalPersistKeepsTheCreditPark(t *testing.T) {
	now := 1800000000.0
	sts := &scriptedSTS{replies: []stsReply{stsOK(now)}}
	chat := &chatSTS{sts: sts, replies: []*zcode.Response{sseCodearts("renewed")}}
	account := freshAccount(t, now+3600)
	// Past-due ladder from an earlier wall: the account is picked again and
	// the pre-turn renewal persists its new key while the stale ladder (streak
	// 2, cool now-5) is still on the row. The old RowFromAccount wrote zeros
	// here, silently losing the ladder; the served turn then clears it.
	// Expiry is judged on the real clock (Account.Expired reads time.Now).
	account.ExpiresAt = float64(time.Now().Unix()) - 100
	account.CreditCoolUntil = now - 5
	account.CreditStreak = 2
	path := filepath.Join(t.TempDir(), "state.json")
	if err := codearts.SaveState(path, []*codearts.Account{account}); err != nil {
		t.Fatal(err)
	}
	renewer := &codearts.Renewer{Transport: chat, Now: func() float64 { return now }, STSURL: "https://sts.example/token"}
	renewer.Persist = func(a *codearts.Account) { _ = codearts.PersistAccount(path, a) }
	dispatcher := codearts.NewPoolDispatcher(&codearts.Pool{Accounts: codearts.LoadState(path)}, renewer)
	dispatcher.Now = func() float64 { return now }
	dispatcher.Transport = chat
	dispatcher.BaseURL = "http://chat.local"
	// The gateway binds the dispatcher's persist to the same upsert.
	dispatcher.Persist = func(a *codearts.Account) { _ = codearts.PersistAccount(path, a) }
	live := dispatcher.Accounts()[0]

	var events []contracts.CanonicalEvent
	if err := dispatcher.Stream(codeartsChatRequest(), func(event contracts.CanonicalEvent) error {
		events = append(events, event)
		return nil
	}); err != nil {
		t.Fatalf("turn through parked-but-expired account: %v", err)
	}
	if chat.chatCalls != 1 {
		t.Fatalf("chat calls = %d, want 1 (a past-due park does not block the turn)", chat.chatCalls)
	}
	row := rowOnDisk(t, path, account.AccountID)
	if row.AccessKey != "AKNEW" {
		t.Fatalf("renewal did not persist the new key: %q", row.AccessKey)
	}
	if live.CreditStreak != 0 || live.CreditCoolUntil != 0 {
		t.Fatalf("served turn must clear the ladder: %d / %v", live.CreditStreak, live.CreditCoolUntil)
	}
	if row.CreditExhaustedStreak != 0 || row.CreditCoolUntil != 0 {
		t.Fatalf("cleared ladder not persisted: %+v", row)
	}

	// The same automatic renewal on a row that is NOT served afterwards: the
	// Persist callback alone must carry the active credit stamp across.
	account2 := freshAccount(t, now+3600)
	account2.AccountID = "acct-park"
	account2.ExpiresAt = float64(time.Now().Unix()) - 100
	account2.CreditCoolUntil = now + 777
	account2.CreditStreak = 2
	path2 := filepath.Join(t.TempDir(), "state.json")
	if err := codearts.SaveState(path2, []*codearts.Account{account2}); err != nil {
		t.Fatal(err)
	}
	sts2 := &scriptedSTS{replies: []stsReply{stsOK(now)}}
	chat2 := &chatSTS{sts: sts2, replies: []*zcode.Response{{StatusCode: 400, Body: []byte(`{"message":"bad"}`)}}}
	renewer2 := &codearts.Renewer{Transport: chat2, Now: func() float64 { return now }, STSURL: "https://sts.example/token"}
	renewer2.Persist = func(a *codearts.Account) { _ = codearts.PersistAccount(path2, a) }
	live2 := codearts.LoadState(path2)[0]
	if err := renewer2.EnsureFresh(live2); err != nil {
		t.Fatalf("renewal: %v", err)
	}
	if chat2.chatCalls != 0 {
		t.Fatalf("EnsureFresh alone must not send chat: %d", chat2.chatCalls)
	}
	kept := rowOnDisk(t, path2, "acct-park")
	if kept.AccessKey != "AKNEW" || kept.CreditCoolUntil != now+777 || kept.CreditExhaustedStreak != 2 {
		t.Fatalf("renewal persist clobbered the credit stamp: %+v", kept)
	}
}

// renewableAccount is a healthy renewable row with a far-future STS expiry.
// It carries a real DPoP key pair: the state file only persists the login
// context (and therefore HasDpop) when a key pair is present, and a row
// without one cannot renew and is never picked.
func renewableAccount(id, accessKey string) *codearts.Account {
	pair := codearts.GenerateDPoPKeypair(nil)
	return &codearts.Account{
		AccountID: id, AccessKey: accessKey, SecretKey: "SK-" + id, SecurityToken: "ST-" + id,
		RefreshToken: "rt-" + id, HasDpop: true, DPoP: &pair, PKCEVerifier: "verifier-" + id,
		Enabled: true, ExpiresAt: 4102444800,
	}
}

// accountScript routes each chat call by the AccessKey in the signed
// Authorization header, consuming that account's replies in order (last
// repeats). Optional per-call delays let concurrency tests line up.
type accountScript struct {
	mu      sync.Mutex
	replies map[string][]*zcode.Response
	used    map[string]int
	calls   map[string]int
	order   []string
	held    func(accessKey string)
	delay   chan struct{}
}

func (s *accountScript) Do(method, url string, headers map[string]string, body []byte) (*zcode.Response, error) {
	auth := headers["Authorization"]
	key := ""
	if start := strings.Index(auth, "Access="); start >= 0 {
		rest := auth[start+len("Access="):]
		if comma := strings.Index(rest, ","); comma >= 0 {
			rest = rest[:comma]
		}
		key = rest
	}
	s.mu.Lock()
	if s.calls == nil {
		s.calls = map[string]int{}
	}
	if s.used == nil {
		s.used = map[string]int{}
	}
	s.calls[key]++
	index := s.used[key]
	s.used[key]++
	s.order = append(s.order, key)
	answers := s.replies[key]
	if s.held != nil {
		s.held(key)
	}
	delay := s.delay
	s.mu.Unlock()
	if delay != nil {
		<-delay
	}
	if len(answers) == 0 {
		return &zcode.Response{StatusCode: 200, Body: sseCodearts("ok-" + key).Body}, nil
	}
	if index >= len(answers) {
		index = len(answers) - 1
	}
	chosen := answers[index]
	copied := *chosen
	if chosen.Headers != nil {
		copied.Headers = map[string]string{}
		for key, value := range chosen.Headers {
			copied.Headers[key] = value
		}
	}
	return &copied, nil
}

func (s *accountScript) counts() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]int{}
	for key, value := range s.calls {
		out[key] = value
	}
	return out
}

func (s *accountScript) sequence() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.order...)
}

// creditWallReply is the measured 400 credit-wall body shape.
func creditWallReply() *zcode.Response {
	return &zcode.Response{StatusCode: 400, Body: []byte(`{"error_code":"TM.00001050","error_msg":"积分不足"}`)}
}

// newCreditDispatcher builds a dispatcher over the given accounts with the
// scripted transport and an in-memory state file. Returns the dispatcher,
// the state path, and the renewer.
func newCreditDispatcher(t *testing.T, upstream codearts.Transport, accounts []*codearts.Account, now *float64) (*codearts.PoolDispatcher, string, *codearts.Renewer) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.json")
	if err := codearts.SaveState(path, accounts); err != nil {
		t.Fatal(err)
	}
	renewer := &codearts.Renewer{Transport: upstream}
	renewer.Persist = func(account *codearts.Account) { _ = codearts.PersistAccount(path, account) }
	dispatcher := codearts.NewPoolDispatcher(&codearts.Pool{Accounts: codearts.LoadState(path)}, renewer)
	dispatcher.Transport = upstream
	dispatcher.BaseURL = "http://chat.local"
	dispatcher.Persist = func(account *codearts.Account) { _ = codearts.PersistAccount(path, account) }
	if now != nil {
		value := *now
		dispatcher.Now = func() float64 { return value }
	}
	return dispatcher, path, renewer
}

func textOf(events []contracts.CanonicalEvent) string {
	var out strings.Builder
	for _, event := range events {
		if event.Type == contracts.EventTypeTextDelta && event.Delta != nil {
			out.WriteString(*event.Delta)
		}
	}
	return out.String()
}

// TestAPickSkipsAccountsParkedOnTheCreditWallUntilTheParkLapses ports
// test_wall_parked_account_is_skipped_by_pick: a1 cool now+300, a2 healthy ->
// a2,a2,a2; once a1's park is in the past -> a2,a1,a2,a1 (cursor advances).
func TestAPickSkipsAccountsParkedOnTheCreditWallUntilTheParkLapses(t *testing.T) {
	now := 1800000000.0
	a1, a2 := renewableAccount("a1", "AKA"), renewableAccount("a2", "AKB")
	a1.CreditCoolUntil = now + 300
	dispatcher, _, _ := newCreditDispatcher(t, &accountScript{}, []*codearts.Account{a1, a2}, &now)
	picks := func(count int) []string {
		out := []string{}
		for i := 0; i < count; i++ {
			account, err := dispatcher.Pick()
			if err != nil {
				t.Fatalf("pick %d: %v", i, err)
			}
			out = append(out, account.AccountID)
		}
		return out
	}
	if got := strings.Join(picks(3), ","); got != "a2,a2,a2" {
		t.Fatalf("parked a1 must be skipped: %s", got)
	}
	dispatcher.Accounts()[0].CreditCoolUntil = now - 1
	if got := strings.Join(picks(4), ","); got != "a2,a1,a2,a1" {
		t.Fatalf("after the park lapses both rotate: %s", got)
	}
}

// TestPickSkipsUnusableRowsAndHonorsExcludeAndTheQuotaGuard covers the rest
// of the legacy _pick predicate: can_serve, guards.quota_blocked, exclude.
func TestPickSkipsUnusableRowsAndHonorsExcludeAndTheQuotaGuard(t *testing.T) {
	now := 1800000000.0
	rows := []*codearts.Account{renewableAccount("healthy", "AKH")}
	disabled := renewableAccount("disabled", "AKD")
	disabled.Enabled = false
	rows = append(rows, disabled)
	noRefresh := renewableAccount("no-refresh", "AKN")
	noRefresh.RefreshToken = ""
	rows = append(rows, noRefresh)
	noDPoP := renewableAccount("no-dpop", "AKP")
	// HasDpop is derived from the stored key pair: without the pair the row
	// cannot renew and cannot serve.
	noDPoP.DPoP = nil
	noDPoP.HasDpop = false
	rows = append(rows, noDPoP)
	revoked := renewableAccount("revoked", "AKR")
	revoked.RefreshRevoked = true
	rows = append(rows, revoked)
	guarded := renewableAccount("guarded", "AKG")
	rows = append(rows, guarded)
	rows = append(rows, renewableAccount("excluded", "AKE"))

	dispatcher, _, _ := newCreditDispatcher(t, &accountScript{}, rows, &now)
	quota := guards.NewQuotaState("", map[string]float64{"codearts": 3600})
	zero := 0.0
	quota.SetQuota("codearts", "intl", "guarded", &zero, "usd", nil)
	dispatcher.Quota = quota

	seen := map[string]int{}
	for i := 0; i < 6; i++ {
		account, err := dispatcher.Pick("excluded")
		if err != nil {
			t.Fatalf("pick %d: %v", i, err)
		}
		seen[account.AccountID]++
	}
	if seen["healthy"] != 6 || len(seen) != 1 {
		t.Fatalf("only the healthy unguarded unexcluded row may be picked: %v", seen)
	}
	// Excluding the last usable row leaves nothing: the first pick raises
	// no_capacity, not a credit wall.
	_, err := dispatcher.Pick("healthy", "excluded")
	var native *zcode.UpstreamError
	if !errors.As(err, &native) {
		t.Fatalf("err = %T %v, want *UpstreamError", err, err)
	}
	if native.Status != 503 || native.Code != "no_capacity" || native.Type != "server_error" || native.Message != codearts.NoCapacityMessage {
		t.Fatalf("no capacity error: %+v", native)
	}
	if len(native.Headers) != 0 || native.Decision != nil {
		t.Fatalf("no_capacity carries no headers and no decision: %+v", native)
	}
	if native.Message != "没有可用的 CodeArts 账号：需要在控制台导入一个已登录的 CodeArts Agent 账号（含 refresh_token 与 DPoP 私钥）" {
		t.Fatalf("legacy no-capacity text drifted: %q", native.Message)
	}

	// A pool whose rows are all unusable answers the same way.
	dead := codearts.NewPoolDispatcher(&codearts.Pool{Accounts: []*codearts.Account{disabled, revoked}}, nil)
	_, err = dead.Pick()
	if !errors.As(err, &native) || native.Code != "no_capacity" {
		t.Fatalf("dead pool: %T %v", err, err)
	}
}

// fixedClock pins the dispatcher's clock so tests can assert exact stamps
// and whole-second Retry-After values.
func fixedClock(now float64) *float64 { return &now }

// TestATurnRotatesPastSpentAccountsAndServesFromTheHealthySibling is the
// oracle's three-account case: two spent (400 TM.00001050) then one healthy.
// The healthy account serves; both spent ones are parked ~now+600 with streak
// 1 on disk; the healthy row stays clean.
func TestATurnRotatesPastSpentAccountsAndServesFromTheHealthySibling(t *testing.T) {
	now := 1800000000.0
	// The legacy picker walks ready[cursor % len(ready)]; with three ready
	// rows [a,b,c] and cursor 0 the visit order is a, then ready[1] of [b,c]
	// = c, then the remaining b. So a and c answer the wall and b serves.
	upstream := &accountScript{replies: map[string][]*zcode.Response{
		"AKA": {creditWallReply()},
		"AKC": {creditWallReply()},
		"AKB": {sseCodearts("from-the-healthy-one")},
	}}
	dispatcher, path, _ := newCreditDispatcher(t, upstream, []*codearts.Account{
		renewableAccount("a", "AKA"), renewableAccount("b", "AKB"), renewableAccount("c", "AKC"),
	}, fixedClock(now))

	var events []contracts.CanonicalEvent
	if err := dispatcher.Stream(codeartsChatRequest(), func(event contracts.CanonicalEvent) error {
		events = append(events, event)
		return nil
	}); err != nil {
		t.Fatalf("turn: %v", err)
	}
	if got := textOf(events); got != "from-the-healthy-one" {
		t.Fatalf("text = %q", got)
	}
	if got := strings.Join(upstream.sequence(), ","); got != "AKA,AKC,AKB" {
		t.Fatalf("wire order = %s, want AKA,AKC,AKB (legacy cursor order)", got)
	}
	for _, id := range []string{"a", "c"} {
		row := rowOnDisk(t, path, id)
		if row.CreditExhaustedStreak != 1 || row.CreditCoolUntil != now+600 {
			t.Fatalf("spent %s not parked at now+600 streak 1: %+v", id, row)
		}
	}
	healthy := rowOnDisk(t, path, "b")
	if healthy.CreditExhaustedStreak != 0 || healthy.CreditCoolUntil != 0 {
		t.Fatalf("healthy row must stay clean: %+v", healthy)
	}
	// A second turn inside the park goes straight to the healthy account.
	before := upstream.counts()
	if err := dispatcher.Stream(codeartsChatRequest(), func(contracts.CanonicalEvent) error { return nil }); err != nil {
		t.Fatalf("second turn: %v", err)
	}
	after := upstream.counts()
	if after["AKB"]-before["AKB"] != 1 || after["AKA"] != before["AKA"] || after["AKC"] != before["AKC"] {
		t.Fatalf("parked rows must not be probed again inside the park: before=%v after=%v", before, after)
	}
}

// TestProbeCapBoundsHowManySpentAccountsOneTurnTries: with three spent rows,
// the number parked equals min(cap, 3), each at streak 1, and the raised
// error is the pool credit wall (adapter-layer 429 / Retry-After 600), never
// the per-account message.
func TestProbeCapBoundsHowManySpentAccountsOneTurnTries(t *testing.T) {
	for _, capValue := range []int{1, 2, 4} {
		t.Run(fmt.Sprintf("probe_cap=%d", capValue), func(t *testing.T) {
			now := 1800000000.0
			upstream := &accountScript{replies: map[string][]*zcode.Response{
				"AKA": {creditWallReply()}, "AKB": {creditWallReply()}, "AKC": {creditWallReply()},
			}}
			dispatcher, path, _ := newCreditDispatcher(t, upstream, []*codearts.Account{
				renewableAccount("a", "AKA"), renewableAccount("b", "AKB"), renewableAccount("c", "AKC"),
			}, fixedClock(now))
			dispatcher.ProbeCap = capValue

			err := dispatcher.Stream(codeartsChatRequest(), func(contracts.CanonicalEvent) error { return nil })
			var native *zcode.UpstreamError
			if !errors.As(err, &native) {
				t.Fatalf("err = %T %v, want *UpstreamError", err, err)
			}
			if native.Status != 429 || native.Code != "credit_exhausted" || native.Type != "rate_limit_error" {
				t.Fatalf("pool wall envelope: %d %s %s", native.Status, native.Code, native.Type)
			}
			if native.Message != "CodeArts 积分已耗尽：本轮探测的账号都在积分冷却中，请等待恢复或补充积分" {
				t.Fatalf("pool wall message: %q", native.Message)
			}
			if native.Headers["Retry-After"] != "600" || native.Decision != nil {
				t.Fatalf("pool wall headers=%v decision=%v, want Retry-After 600 and no decision", native.Headers, native.Decision)
			}
			wantParked := capValue
			if wantParked > 3 {
				wantParked = 3
			}
			total := 0
			for _, id := range []string{"a", "b", "c"} {
				row := rowOnDisk(t, path, id)
				total += upstream.counts()[strings.ToUpper("AK"+id)]
				if row.CreditExhaustedStreak == 1 {
					if row.CreditCoolUntil != now+600 {
						t.Fatalf("%s parked at %v, want %v", id, row.CreditCoolUntil, now+600)
					}
					continue
				}
				if row.CreditExhaustedStreak != 0 || row.CreditCoolUntil != 0 {
					t.Fatalf("%s unexpected park: %+v", id, row)
				}
			}
			parked := 0
			for _, id := range []string{"a", "b", "c"} {
				if rowOnDisk(t, path, id).CreditExhaustedStreak == 1 {
					parked++
				}
			}
			if parked != wantParked {
				t.Fatalf("parked = %d, want min(%d,3) = %d", parked, capValue, wantParked)
			}
			if total != wantParked {
				t.Fatalf("upstream calls = %d, want %d (one probe per parked account)", total, wantParked)
			}
		})
	}
}

// TestPoolWallRetryAfterIsTheEarliestParkInWholeSeconds: the pool wall's
// Retry-After is the whole-second floored wait until the account this turn
// probed lapses (600 at rung 1), matching legacy max(1, int(retry_after)).
func TestPoolWallRetryAfterIsTheEarliestParkInWholeSeconds(t *testing.T) {
	now := 1800000000.0
	upstream := &accountScript{replies: map[string][]*zcode.Response{"AKA": {creditWallReply()}}}
	dispatcher, _, _ := newCreditDispatcher(t, upstream, []*codearts.Account{renewableAccount("a", "AKA")}, fixedClock(now))
	dispatcher.ProbeCap = 1
	err := dispatcher.Stream(codeartsChatRequest(), func(contracts.CanonicalEvent) error { return nil })
	var native *zcode.UpstreamError
	if !errors.As(err, &native) {
		t.Fatalf("err = %T %v", err, err)
	}
	if native.Headers["Retry-After"] != "600" {
		t.Fatalf("Retry-After = %q, want 600", native.Headers["Retry-After"])
	}
	if len(native.Headers) != 1 {
		t.Fatalf("only Retry-After belongs on the error: %v", native.Headers)
	}
}

// TestPoolWallWaitFloorsToWholeSecondsAndNeverGoesBelowOne drives the
// wait computation on a fractional clock: the park stamp is written at the
// base instant, then the clock has moved by delta when the pool wall is
// assembled. Remaining = 600 - delta; int() truncates (99.9 -> 99, 1.7 -> 1)
// and max(1, .) clamps a sub-second wait to 1.
func TestPoolWallWaitFloorsToWholeSecondsAndNeverGoesBelowOne(t *testing.T) {
	base := 1800000000.0
	for _, tc := range []struct {
		name  string
		delta float64
		want  string
	}{
		{"99.9 s remaining -> 99", 500.1, "99"},
		{"100 s remaining -> 100", 500, "100"},
		{"0.4 s remaining -> 1", 599.6, "1"},
		{"1.7 s remaining -> 1", 598.3, "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			armed, firstRead := false, false
			upstream := &accountScript{
				replies: map[string][]*zcode.Response{"AKA": {creditWallReply()}},
				held:    func(string) { armed = true },
			}
			dispatcher, _, _ := newCreditDispatcher(t, upstream, []*codearts.Account{renewableAccount("a", "AKA")}, nil)
			dispatcher.Now = func() float64 {
				if !armed {
					return base
				}
				if !firstRead {
					firstRead = true
					return base
				}
				return base + tc.delta
			}
			err := dispatcher.Stream(codeartsChatRequest(), func(contracts.CanonicalEvent) error { return nil })
			var native *zcode.UpstreamError
			if !errors.As(err, &native) {
				t.Fatalf("err = %T %v", err, err)
			}
			if native.Headers["Retry-After"] != tc.want {
				t.Fatalf("Retry-After = %q, want %q", native.Headers["Retry-After"], tc.want)
			}
			if native.Code != "credit_exhausted" || native.Status != 429 {
				t.Fatalf("envelope: %+v", native)
			}
		})
	}
}

// TestPoolThatIsAlreadyAllParkedAnswersNoCapacityWithoutCallingUpstream: the
// first pick of a turn finds nothing ready and nobody was probed, so the
// error is legacy's original NoCapacity, not the pool credit wall.
func TestPoolThatIsAlreadyAllParkedAnswersNoCapacityWithoutCallingUpstream(t *testing.T) {
	now := 1800000000.0
	a, b := renewableAccount("a", "AKA"), renewableAccount("b", "AKB")
	a.CreditStreak, a.CreditCoolUntil = 2, now+900
	b.CreditStreak, b.CreditCoolUntil = 1, now+300
	upstream := &accountScript{}
	dispatcher, _, _ := newCreditDispatcher(t, upstream, []*codearts.Account{a, b}, fixedClock(now))

	err := dispatcher.Stream(codeartsChatRequest(), func(contracts.CanonicalEvent) error { return nil })
	var native *zcode.UpstreamError
	if !errors.As(err, &native) {
		t.Fatalf("err = %T %v, want *UpstreamError", err, err)
	}
	if native.Status != 503 || native.Code != "no_capacity" || native.Type != "server_error" {
		t.Fatalf("already-parked pool: %d %s %s", native.Status, native.Code, native.Type)
	}
	if native.Message != codearts.NoCapacityMessage {
		t.Fatalf("message = %q", native.Message)
	}
	if len(native.Headers) != 0 || native.Decision != nil {
		t.Fatalf("no_capacity must carry no Retry-After and no decision: %+v", native)
	}
	if len(upstream.counts()) != 0 {
		t.Fatalf("no upstream call may be made: %v", upstream.counts())
	}
	// Once the earliest park lapses the account is picked again, and a
	// healthy answer clears its ladder (persisted).
	later := now + 301
	dispatcher.Now = func() float64 { return later }
	upstream.replies = map[string][]*zcode.Response{"AKB": {sseCodearts("refilled")}}
	var events []contracts.CanonicalEvent
	if err := dispatcher.Stream(codeartsChatRequest(), func(event contracts.CanonicalEvent) error {
		events = append(events, event)
		return nil
	}); err != nil {
		t.Fatalf("turn after lapse: %v", err)
	}
	if textOf(events) != "refilled" {
		t.Fatalf("text = %q", textOf(events))
	}
	if got := strings.Join(upstream.sequence(), ","); got != "AKB" {
		t.Fatalf("wire order = %s, want only AKB", got)
	}
}

// TestAServedTurnOnAReopenedParkedAccountClearsTheLadder: b was parked with
// streak 2 and its park is in the past; a successful turn resets both fields
// in memory and on disk, so the next wall starts again at 600 s / streak 1.
func TestAServedTurnOnAReopenedParkedAccountClearsTheLadder(t *testing.T) {
	now := 1800000000.0
	b := renewableAccount("b", "AKB")
	b.CreditStreak = 2
	b.CreditCoolUntil = now - 5
	upstream := &accountScript{replies: map[string][]*zcode.Response{"AKB": {sseCodearts("back")}}}
	dispatcher, path, _ := newCreditDispatcher(t, upstream, []*codearts.Account{b}, fixedClock(now))

	if err := dispatcher.Stream(codeartsChatRequest(), func(contracts.CanonicalEvent) error { return nil }); err != nil {
		t.Fatalf("turn: %v", err)
	}
	live := dispatcher.Accounts()[0]
	if live.CreditStreak != 0 || live.CreditCoolUntil != 0 {
		t.Fatalf("served turn left ladder: %d / %v", live.CreditStreak, live.CreditCoolUntil)
	}
	row := rowOnDisk(t, path, "b")
	if row.CreditExhaustedStreak != 0 || row.CreditCoolUntil != 0 {
		t.Fatalf("disk row not cleared: %+v", row)
	}
	// The ladder restarts: the next wall is rung 1 again.
	upstream.replies["AKB"] = []*zcode.Response{creditWallReply()}
	upstream.used = nil
	if err := dispatcher.Stream(codeartsChatRequest(), func(contracts.CanonicalEvent) error { return nil }); err == nil {
		t.Fatal("expected the pool wall")
	}
	row = rowOnDisk(t, path, "b")
	if row.CreditExhaustedStreak != 1 || row.CreditCoolUntil != now+600 {
		t.Fatalf("ladder did not restart: %+v", row)
	}
}

// TestASingleSpentAccountAnswersThePoolWallNotItsOwnMessage: one walled
// account -> parked, then the pool wall (pool text, Retry-After 600), not the
// raw 400 message of the account.
func TestASingleSpentAccountAnswersThePoolWallNotItsOwnMessage(t *testing.T) {
	now := 1800000000.0
	upstream := &accountScript{replies: map[string][]*zcode.Response{"AKA": {creditWallReply()}}}
	dispatcher, path, _ := newCreditDispatcher(t, upstream, []*codearts.Account{renewableAccount("a", "AKA")}, fixedClock(now))
	err := dispatcher.Stream(codeartsChatRequest(), func(contracts.CanonicalEvent) error { return nil })
	var native *zcode.UpstreamError
	if !errors.As(err, &native) || native.Code != "credit_exhausted" {
		t.Fatalf("err = %T %v", err, err)
	}
	if native.Message != codearts.PoolCreditExhaustedMessage || native.Message == "CodeArts 积分已耗尽：TM.00001050: 积分不足" {
		t.Fatalf("first wall must already be the pool text: %q", native.Message)
	}
	if upstream.counts()["AKA"] != 1 {
		t.Fatalf("calls = %d", upstream.counts()["AKA"])
	}
	row := rowOnDisk(t, path, "a")
	if row.CreditExhaustedStreak != 1 || row.CreditCoolUntil != now+600 {
		t.Fatalf("not parked: %+v", row)
	}
}

// TestNonCreditFailuresNeitherParkNorRotate: a plain 400 invalid_request and
// a plain 429 rate_limited come back as-is; the sibling is never tried and
// no credit field changes.
func TestNonCreditFailuresNeitherParkNorRotate(t *testing.T) {
	cases := []struct {
		name     string
		reply    *zcode.Response
		wantCode string
	}{
		{"plain 400 invalid_request", &zcode.Response{StatusCode: 400, Body: []byte(`{"error_code":"XX.999","error_msg":"weird"}`)}, "invalid_request"},
		{"plain 429 rate_limited", &zcode.Response{StatusCode: 429, Body: []byte(`{"error_code":"X.429","error_msg":"slow down"}`)}, "rate_limited"},
		{"pool busy TM.00001041", &zcode.Response{StatusCode: 400, Body: []byte(`{"error_code":"TM.00001041","error_msg":"concurrency full"}`)}, "pool_busy"},
		{"forbidden TM.00001005", &zcode.Response{StatusCode: 403, Body: []byte(`{"error_code":"TM.00001005","error_msg":"not purchased"}`)}, "forbidden"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now := 1800000000.0
			upstream := &accountScript{replies: map[string][]*zcode.Response{"AKA": {tc.reply}, "AKB": {sseCodearts("should-not-be-used")}}}
			dispatcher, path, _ := newCreditDispatcher(t, upstream, []*codearts.Account{
				renewableAccount("a", "AKA"), renewableAccount("b", "AKB"),
			}, fixedClock(now))
			err := dispatcher.Stream(codeartsChatRequest(), func(contracts.CanonicalEvent) error { return nil })
			var native *zcode.UpstreamError
			if !errors.As(err, &native) || native.Code != tc.wantCode {
				t.Fatalf("err = %T %v, want code %s", err, err, tc.wantCode)
			}
			if native.Message == codearts.PoolCreditExhaustedMessage {
				t.Fatalf("must not be rewritten to the pool wall: %q", native.Message)
			}
			if got := strings.Join(upstream.sequence(), ","); got != "AKA" {
				t.Fatalf("no rotation for a non-credit failure: %s", got)
			}
			row := rowOnDisk(t, path, "a")
			if row.CreditExhaustedStreak != 0 || row.CreditCoolUntil != 0 {
				t.Fatalf("no park for a non-credit failure: %+v", row)
			}
			if rowOnDisk(t, path, "b").CreditExhaustedStreak != 0 {
				t.Fatal("sibling must stay clean")
			}
		})
	}
}

// TestAnEmitFailureAfterOutputStopsTheTurnWithoutParking: once the consumer
// has seen an event, a failure is returned untouched and no rotation or park
// happens even if the late error is a credit wall.
func TestAnEmitFailureAfterOutputStopsTheTurnWithoutParking(t *testing.T) {
	now := 1800000000.0
	// emit error on the very first event: the client already "started".
	upstream := &accountScript{replies: map[string][]*zcode.Response{"AKA": {sseCodearts("partial")}}}
	dispatcher, path, _ := newCreditDispatcher(t, upstream, []*codearts.Account{
		renewableAccount("a", "AKA"), renewableAccount("b", "AKB"),
	}, fixedClock(now))
	consumerErr := errors.New("client went away")
	err := dispatcher.Stream(codeartsChatRequest(), func(contracts.CanonicalEvent) error { return consumerErr })
	if err == nil || !strings.Contains(err.Error(), consumerErr.Error()) {
		t.Fatalf("emit failure must surface: %v", err)
	}
	if got := strings.Join(upstream.sequence(), ","); got != "AKA" {
		t.Fatalf("no rotation after started: %s", got)
	}
	if rowOnDisk(t, path, "a").CreditExhaustedStreak != 0 {
		t.Fatal("emit failure must not park")
	}
}

// TestConcurrentTurnsShareThePoolWithoutRaces drives many turns across
// healthy and walled seats at once: every turn either succeeds or returns the
// pool wall; no seat is probed more than its walled reply allows beyond the
// per-turn cap; and the parked rows end at consistent streak/cool values.
// Run with -race to exercise the cursor, per-account refresh locks and persist.
func TestConcurrentTurnsShareThePoolWithoutRaces(t *testing.T) {
	now := 1800000000.0
	upstream := &accountScript{replies: map[string][]*zcode.Response{
		"AKA": {creditWallReply()},
		"AKB": {sseCodearts("b-serves")},
		"AKC": {creditWallReply()},
	}}
	dispatcher, path, _ := newCreditDispatcher(t, upstream, []*codearts.Account{
		renewableAccount("a", "AKA"), renewableAccount("b", "AKB"), renewableAccount("c", "AKC"),
	}, fixedClock(now))
	var wg sync.WaitGroup
	errs := make(chan error, 24)
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := dispatcher.Stream(codeartsChatRequest(), func(contracts.CanonicalEvent) error { return nil })
			if err != nil {
				var native *zcode.UpstreamError
				if !errors.As(err, &native) || native.Code != "credit_exhausted" {
					errs <- fmt.Errorf("unexpected error: %T %v", err, err)
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	// a and c were walled; whichever turns reached them parked them at rung 1
	// or 2 with a matching stamp, never to an inconsistent value.
	for _, id := range []string{"a", "c"} {
		row := rowOnDisk(t, path, id)
		if row.CreditExhaustedStreak < 1 || row.CreditExhaustedStreak > codearts.CreditStreakCap {
			t.Fatalf("%s streak = %d", id, row.CreditExhaustedStreak)
		}
		wantRung := map[int]float64{1: 600, 2: 1200, 3: 2400, 4: 3600, 5: 3600, 6: 3600}[row.CreditExhaustedStreak]
		if row.CreditCoolUntil != now+wantRung {
			t.Fatalf("%s streak %d parked until %v, want %v", id, row.CreditExhaustedStreak, row.CreditCoolUntil, now+wantRung)
		}
	}
	if b := rowOnDisk(t, path, "b"); b.CreditExhaustedStreak != 0 || b.CreditCoolUntil != 0 {
		t.Fatalf("healthy b touched: %+v", b)
	}
	loaded := codearts.LoadState(path)
	if len(loaded) != 3 {
		t.Fatalf("concurrent upserts lost rows: %d", len(loaded))
	}
	for _, row := range loaded {
		if row.AccessKey == "" || row.RefreshToken == "" {
			t.Fatalf("row damaged by concurrent persist: %+v", row)
		}
	}
}

func TestCreditLadderConstantsMatchLegacy(t *testing.T) {
	if codearts.CreditCooldownSeconds != 600.0 || codearts.CreditCooldownCapSeconds != 3600.0 || codearts.CreditStreakCap != 6 || codearts.CreditProbeCap != 4 {
		t.Fatalf("constants drifted: %v %v %v %v", codearts.CreditCooldownSeconds, codearts.CreditCooldownCapSeconds, codearts.CreditStreakCap, codearts.CreditProbeCap)
	}
	if math.Pow(2, float64(codearts.CreditStreakCap-1))*codearts.CreditCooldownSeconds < codearts.CreditCooldownCapSeconds {
		t.Fatal("ladder must reach the cap by streak 6")
	}
}
