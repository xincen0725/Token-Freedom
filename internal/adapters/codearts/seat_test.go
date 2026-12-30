package codearts_test

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/codearts"
	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// TestPoolBusyEnvelopeFollowsLegacyPoolBusy pins legacy errors.PoolBusy:
// 429 pool_busy rate_limit_error, Retry-After rounded UP and never below 1,
// no Decision attached.
func TestPoolBusyEnvelopeFollowsLegacyPoolBusy(t *testing.T) {
	cases := []struct {
		name       string
		retryAfter float64
		wantHeader string
	}{
		{"5.0 -> 5", 5.0, "5"},
		{"default-ish 1.0 -> 1", 1.0, "1"},
		{"0.2 -> 1", 0.2, "1"},
		{"5.9 -> 6 (ceil, unlike credit's floor)", 5.9, "6"},
		{"0 -> 1 (never zero)", 0, "1"},
		{"-3 -> 1", -3, "1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := codearts.PoolBusyError("座位满了", tc.retryAfter)
			if err.Status != 429 || err.Code != "pool_busy" || err.Type != "rate_limit_error" {
				t.Fatalf("envelope: %d %s %s", err.Status, err.Code, err.Type)
			}
			if err.Headers["Retry-After"] != tc.wantHeader {
				t.Fatalf("Retry-After = %q, want %q", err.Headers["Retry-After"], tc.wantHeader)
			}
			if len(err.Headers) != 1 {
				t.Fatalf("only Retry-After belongs on it: %v", err.Headers)
			}
			if err.Message != "座位满了" {
				t.Fatalf("message = %q", err.Message)
			}
			if err.Decision != nil {
				t.Fatalf("PoolBusy carries no decision: %+v", err.Decision)
			}
		})
	}
	if got := codearts.SeatBusyMessage(); got != "CodeArts 账号并发已满（2/2），请稍后重试" {
		t.Fatalf("seat busy text = %q", got)
	}
	if codearts.SeatWaitSeconds != 5.0 || codearts.MaxSessions != 2 {
		t.Fatalf("constants: wait=%v max=%d", codearts.SeatWaitSeconds, codearts.MaxSessions)
	}
}

// blockerTransport holds every chat call until release is closed (or the
// call's context is not involved: Transport.Do has no context, so the hold is
// an explicit gate the test opens).
type blockerTransport struct {
	entered chan string
	release chan struct{}
	calls   atomic.Int32
}

func newBlockerTransport() *blockerTransport {
	return &blockerTransport{entered: make(chan string, 16), release: make(chan struct{})}
}

func (b *blockerTransport) Do(method, url string, headers map[string]string, body []byte) (*zcode.Response, error) {
	b.calls.Add(1)
	key := ""
	auth := headers["Authorization"]
	if start := strings.Index(auth, "Access="); start >= 0 {
		rest := auth[start+len("Access="):]
		if comma := strings.Index(rest, ","); comma >= 0 {
			rest = rest[:comma]
		}
		key = rest
	}
	select {
	case b.entered <- key:
	default:
	}
	<-b.release
	return sseCodearts("served-" + key), nil
}

// TestASaturatedAccountAnswersPoolBusyAfterTheSeatWait: MaxSessions turns of
// one account are in flight; the next waits the whole seat wait and then
// gets 429 pool_busy with the legacy message and Retry-After 5, without any
// upstream call. Releasing one in-flight turn frees a seat for the next.
func TestASaturatedAccountAnswersPoolBusyAfterTheSeatWait(t *testing.T) {
	seats := codearts.NewSeats()
	seat := seats.For("acct-a")
	if !seat.Take() || !seat.Take() {
		t.Fatal("two seats must be takeable (MaxSessions=2)")
	}
	upstream := &blockerTransport{entered: make(chan string, 4), release: make(chan struct{})}
	account := renewableAccount("acct-a", "AKA")
	client := &codearts.Client{BaseURL: "http://chat.local", Account: *account, Transport: upstream, Seats: seats, SeatWait: 30 * time.Millisecond}

	started := time.Now()
	events, err := collect(t, client)
	elapsed := time.Since(started)
	if err == nil {
		t.Fatalf("saturated seat must answer PoolBusy, got events %+v", events)
	}
	if err.Status != 429 || err.Code != "pool_busy" || err.Type != "rate_limit_error" {
		t.Fatalf("envelope: %d %s %s", err.Status, err.Code, err.Type)
	}
	if err.Message != "CodeArts 账号并发已满（2/2），请稍后重试" {
		t.Fatalf("message = %q", err.Message)
	}
	if err.Headers["Retry-After"] != "5" {
		t.Fatalf("Retry-After = %q, want 5 (legacy retry_after=5.0)", err.Headers["Retry-After"])
	}
	if err.Decision != nil {
		t.Fatalf("PoolBusy must carry no decision: %+v", err.Decision)
	}
	if upstream.calls.Load() != 0 {
		t.Fatalf("a busy seat must not send upstream: calls=%d", upstream.calls.Load())
	}
	if elapsed < 25*time.Millisecond {
		t.Fatalf("the turn must wait the seat wait before giving up: elapsed %v", elapsed)
	}

	// Free one seat: the next turn proceeds and is served upstream.
	seat.Release()
	done := make(chan struct{})
	go func() {
		defer close(done)
		time.Sleep(10 * time.Millisecond)
		close(upstream.release)
	}()
	got, err := collect(t, client)
	if err != nil {
		t.Fatalf("turn after a seat was freed: %v", err)
	}
	if textOf(got) != "served-AKA" {
		t.Fatalf("text = %q", textOf(got))
	}
	<-done
	if upstream.calls.Load() != 1 {
		t.Fatalf("upstream calls = %d, want 1", upstream.calls.Load())
	}
	// The served turn refunded the seat it took: exactly the one released
	// above is free again, the other remains held by the simulated traffic.
	if !seat.Take() {
		t.Fatal("served turn must refund its seat")
	}
	if seat.Take() {
		t.Fatal("only the one released seat may be free")
	}
	seat.Release()
}

// TestASeatIsRefundedOnEveryExitPath: an upstream error, a consumer emit
// error, and a normal answer all give the seat back; nothing leaks.
func TestASeatIsRefundedOnEveryExitPath(t *testing.T) {
	for _, tc := range []struct {
		name     string
		reply    *zcode.Response
		emitFail bool
		wantErr  bool
	}{
		{"normal answer", sseCodearts("ok"), false, false},
		{"upstream 400", creditWallReply(), false, true},
		{"consumer emit error", sseCodearts("ok"), true, true},
		{"upstream 500", &zcode.Response{StatusCode: 500, Body: []byte(`{"error_msg":"boom"}`)}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seats := codearts.NewSeats()
			account := renewableAccount("acct-a", "AKA")
			upstream := &accountScript{replies: map[string][]*zcode.Response{"AKA": {tc.reply}}}
			client := &codearts.Client{BaseURL: "http://chat.local", Account: *account, Transport: upstream, Seats: seats, SeatWait: 10 * time.Millisecond}
			err := client.Stream(codeartsChatRequest(), func(contracts.CanonicalEvent) error {
				if tc.emitFail {
					return errors.New("consumer gone")
				}
				return nil
			})
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr=%v", err, tc.wantErr)
			}
			// Every one of MaxSessions seats must be takeable again.
			seat := seats.For("acct-a")
			for index := 0; index < codearts.MaxSessions; index++ {
				if !seat.Take() {
					t.Fatalf("seat %d leaked after %s", index, tc.name)
				}
			}
			if seat.Take() {
				t.Fatal("seat table must hold exactly MaxSessions")
			}
		})
	}
}

// TestEachAccountWaitsOnItsOwnSeatBudget: a saturated account A does not
// delay or block a turn for sibling B, which has its own fresh budget.
func TestEachAccountWaitsOnItsOwnSeatBudget(t *testing.T) {
	seats := codearts.NewSeats()
	// Saturate A only.
	if !seats.For("acct-a").Take() || !seats.For("acct-a").Take() {
		t.Fatal("saturate a")
	}
	upstream := newBlockerTransport()
	close(upstream.release) // never block B's answer
	// Through a dispatcher: the first pick is A (cursor 0) -> PoolBusy after
	// the tiny wait; a single-shot Client on B goes straight through.
	a := renewableAccount("acct-a", "AKA")
	b := renewableAccount("acct-b", "AKB")
	aClient := &codearts.Client{BaseURL: "http://chat.local", Account: *a, Transport: upstream, Seats: seats, SeatWait: 20 * time.Millisecond}
	_, err := collect(t, aClient)
	if err == nil || err.Code != "pool_busy" || err.Message != codearts.SeatBusyMessage() {
		t.Fatalf("A must be busy on its own budget: %v", err)
	}
	bClient := &codearts.Client{BaseURL: "http://chat.local", Account: *b, Transport: upstream, Seats: seats, SeatWait: 20 * time.Millisecond}
	got, err := collect(t, bClient)
	if err != nil {
		t.Fatalf("B must not be affected by A's saturated budget: %v", err)
	}
	if textOf(got) != "served-AKB" {
		t.Fatalf("B text = %q", textOf(got))
	}
}

// TestTheSeatIsHeldAcrossTheWholeTurnAndReleasedAfter: two concurrent turns
// for one account both send (the budget is two), and a third concurrent turn
// gets PoolBusy while those two are in flight; after they finish, a fourth
// turn succeeds.
func TestTheSeatIsHeldAcrossTheWholeTurnAndReleasedAfter(t *testing.T) {
	seats := codearts.NewSeats()
	account := renewableAccount("acct-a", "AKA")
	upstream := newBlockerTransport()
	client := &codearts.Client{BaseURL: "http://chat.local", Account: *account, Transport: upstream, Seats: seats, SeatWait: 40 * time.Millisecond}

	var inFlight sync.WaitGroup
	inFlight.Add(2)
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			defer inFlight.Done()
			upErr := client.Stream(codeartsChatRequest(), func(contracts.CanonicalEvent) error { return nil })
			if upErr != nil {
				results <- upErr
				return
			}
			results <- nil
		}()
	}
	// Wait until both turns are inside the transport (both seats held).
	for i := 0; i < 2; i++ {
		select {
		case <-upstream.entered:
		case <-time.After(2 * time.Second):
			t.Fatal("two turns did not reach the transport")
		}
	}
	// A third turn finds both seats held and answers PoolBusy.
	third, err := collect(t, client)
	if err == nil || err.Code != "pool_busy" || third != nil {
		t.Fatalf("third concurrent turn: events=%v err=%v, want PoolBusy", third, err)
	}
	if upstream.calls.Load() != 2 {
		t.Fatalf("third turn must not reach upstream: calls=%d", upstream.calls.Load())
	}
	close(upstream.release)
	inFlight.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatalf("in-flight turn failed: %v", err)
		}
	}
	// Both seats refunded: a later turn goes through.
	if got, err := collect(t, client); err != nil || textOf(got) != "served-AKA" {
		t.Fatalf("turn after release: text=%q err=%v", textOf(got), err)
	}
	if upstream.calls.Load() != 3 {
		t.Fatalf("upstream calls = %d, want 3", upstream.calls.Load())
	}
}

// TestNilSeatsKeepsSingleShotBehaviour: a Client without a seat table sends
// without any budget (all earlier single-shot tests rely on this).
func TestNilSeatsKeepsSingleShotBehaviour(t *testing.T) {
	upstream := newBlockerTransport()
	close(upstream.release)
	account := renewableAccount("acct-a", "AKA")
	client := &codearts.Client{BaseURL: "http://chat.local", Account: *account, Transport: upstream}
	for i := 0; i < 5; i++ {
		got, err := collect(t, client)
		if err != nil || textOf(got) != "served-AKA" {
			t.Fatalf("nil seats turn %d: text=%q err=%v", i, textOf(got), err)
		}
	}
	if upstream.calls.Load() != 5 {
		t.Fatalf("calls = %d", upstream.calls.Load())
	}
}

// TestThePoolDispatcherRotatesPastAPoolBusySeat: account A's seat budget is
// spent by other traffic; a dispatcher turn that picks A gets PoolBusy, which
// legacy stream() re-raises WITHOUT parking or rotating (it is not a credit
// wall). Verify no rotation, no park, and the error envelope.
func TestThePoolDispatcherRotatesPastAPoolBusySeat(t *testing.T) {
	now := 1800000000.0
	upstream := &accountScript{}
	dispatcher, path, _ := newCreditDispatcher(t, upstream, []*codearts.Account{
		renewableAccount("a", "AKA"), renewableAccount("b", "AKB"),
	}, fixedClock(now))
	dispatcher.SeatWait = 15 * time.Millisecond
	// Spend A's two seats.
	seatA := dispatcher.Seats.For("a")
	if !seatA.Take() || !seatA.Take() {
		t.Fatal("saturate a")
	}
	err := dispatcher.Stream(codeartsChatRequest(), func(contracts.CanonicalEvent) error { return nil })
	var native *zcode.UpstreamError
	if !errors.As(err, &native) {
		t.Fatalf("err = %T %v, want *UpstreamError", err, err)
	}
	if native.Status != 429 || native.Code != "pool_busy" || native.Type != "rate_limit_error" {
		t.Fatalf("envelope: %+v", native)
	}
	if native.Message != "CodeArts 账号并发已满（2/2），请稍后重试" || native.Headers["Retry-After"] != "5" || native.Decision != nil {
		t.Fatalf("PoolBusy shape: %+v", native)
	}
	if len(upstream.sequence()) != 0 {
		t.Fatalf("a busy seat must not send upstream: %v", upstream.sequence())
	}
	// Not a credit wall: sibling B is not tried and nothing is parked.
	if rowOnDisk(t, path, "a").CreditExhaustedStreak != 0 || rowOnDisk(t, path, "b").CreditExhaustedStreak != 0 {
		t.Fatal("PoolBusy must not park any account")
	}
	// With A's seats refunded the next turn is served normally (cursor moved).
	seatA.Release()
	seatA.Release()
	if err := dispatcher.Stream(codeartsChatRequest(), func(contracts.CanonicalEvent) error { return nil }); err != nil {
		t.Fatalf("turn after seats freed: %v", err)
	}
}
