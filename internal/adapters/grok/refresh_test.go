package grok_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/grok"
)

// jwt mimics the legacy _jwt fixture helper: alg:none header, then the
// claims, then a stub sig.
func jwt(claims map[string]any) string {
	header, _ := json.Marshal(map[string]any{"alg": "none"})
	payload, _ := json.Marshal(claims)
	enc := func(value []byte) string {
		return base64.RawURLEncoding.EncodeToString(value)
	}
	return enc(header) + "." + enc(payload) + ".sig"
}

// countingExchanger records every exchange and answers success.
type countingExchanger struct {
	mu    sync.Mutex
	calls []string
	delay time.Duration
}

func (e *countingExchanger) Exchange(form map[string]string) (*grok.ExchangeResult, error) {
	e.mu.Lock()
	e.calls = append(e.calls, form["refresh_token"])
	e.mu.Unlock()
	if e.delay > 0 {
		time.Sleep(e.delay)
	}
	return &grok.ExchangeResult{
		StatusCode: 200,
		Payload: map[string]any{
			"access_token":  jwt(map[string]any{"sub": "s"}),
			"refresh_token": "rotated",
			"expires_in":    90000,
		},
	}, nil
}

// failingExchanger answers terminal invalid_grant once per value.
type failingExchanger struct {
	mu   sync.Mutex
	seen []string
	fail bool
}

func (e *failingExchanger) Exchange(form map[string]string) (*grok.ExchangeResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.seen = append(e.seen, form["refresh_token"])
	if e.fail {
		return &grok.ExchangeResult{
			StatusCode: 400,
			Body:       []byte(`{"error":"invalid_grant","error_description":"Refresh token has been revoked"}`),
			Payload:    map[string]any{},
		}, nil
	}
	return nil, errors.New("network timeout")
}

// Hard test one (legacy test_two_concurrent_refreshes_do_not_replay_the_token):
// one exchange, then reuse.
func TestTwoConcurrentRefreshesDoNotReplayTheToken(t *testing.T) {
	exchanger := &countingExchanger{delay: 20 * time.Millisecond}
	account := &grok.Account{UID: "u1", AccessToken: "stale", RefreshToken: "original", ExpiresAt: 0}
	pool := grok.NewPool("") // no file: adopt path finds no sibling

	var wg sync.WaitGroup
	results := make([]map[string]any, 2)
	start := make(chan struct{})
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(slot int) {
			defer wg.Done()
			<-start
			payload, _ := grok.RefreshAccount(account, pool, exchanger, monotonicNow())
			results[slot] = payload
		}(i)
	}
	close(start)
	wg.Wait()

	exchanger.mu.Lock()
	calls := len(exchanger.calls)
	exchanger.mu.Unlock()
	if calls != 1 {
		t.Fatalf("exchanges: %d, want 1 (tokens spent: %v)", calls, exchanger.calls)
	}
	// The loser reuses the winner's fresh token.
	reused := 0
	for _, result := range results {
		if result != nil && result["reused"] == true {
			reused++
		}
	}
	if len(results) == 2 && reused != 1 {
		t.Errorf("reuse count: %d of 2", reused)
	}
	if account.RefreshToken != "rotated" {
		t.Errorf("token not rotated: %q", account.RefreshToken)
	}
}

// Hard test two (legacy test_a_hundred_concurrent_401s_spend_one_token).
func TestAHundredConcurrent401sSpendOneToken(t *testing.T) {
	exchanger := &countingExchanger{delay: 10 * time.Millisecond}
	account := &grok.Account{UID: "u1", AccessToken: "stale", RefreshToken: "only-one", ExpiresAt: 0}
	pool := grok.NewPool("")

	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, _ = grok.RefreshAccount(account, pool, exchanger, monotonicNow())
		}()
	}
	close(start)
	wg.Wait()

	exchanger.mu.Lock()
	calls := len(exchanger.calls)
	exchanger.mu.Unlock()
	if calls != 1 {
		t.Fatalf("100 concurrent 401s must spend ONE token, spent %d", calls)
	}
}

// A transport failure never convicts the account.
func TestATimeoutIsNotAVerdict(t *testing.T) {
	exchanger := &failingExchanger{fail: false}
	account := &grok.Account{UID: "u1", AccessToken: "stale", RefreshToken: "tok", ExpiresAt: 0}
	pool := grok.NewPool("")
	_, upErr := grok.RefreshAccount(account, pool, exchanger, monotonicNow())
	if upErr == nil {
		t.Fatal("transport failure must surface an error")
	}
	if account.RefreshRevoked {
		t.Error("a timeout must not convict the account")
	}
}

// A terminal refusal marks the verdict once.
func TestAVerdictOnlyDescribesTheTokenThatEarnedIt(t *testing.T) {
	exchanger := &failingExchanger{fail: true}
	account := &grok.Account{UID: "u1", AccessToken: "stale", RefreshToken: "tok", ExpiresAt: 0}
	pool := grok.NewPool("")
	_, upErr := grok.RefreshAccount(account, pool, exchanger, monotonicNow())
	if upErr == nil {
		t.Fatal("terminal refusal must surface an error")
	}
	if !account.RefreshRevoked {
		t.Error("invalid_grant must mark the verdict")
	}
	if account.RefreshError == "" {
		t.Error("the error text must be kept verbatim")
	}
}

// A sibling rotated the token: the freshly re-read pool is adopted
// instead of convicting.
func TestASiblingRefreshIsAdoptedInsteadOfConvicting(t *testing.T) {
	dir := t.TempDir()
	statePath := dir + "/state.json"
	pool := grok.NewPool(statePath)
	if err := pool.Upsert(grok.Account{
		UID: "u1", AccessToken: "fresh-at", RefreshToken: "rotated-by-sibling",
		Enabled: true, ExpiresAt: float64(time.Now().UnixNano())/1e9 + 90000,
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	exchanger := &failingExchanger{fail: true} // terminal on first pass
	account := &grok.Account{UID: "u1", AccessToken: "stale", RefreshToken: "old-spent", ExpiresAt: 0}
	_, _ = grok.RefreshAccount(account, pool, exchanger, monotonicNow())
	// The adopt path swapped in the sibling token; the retry then failed
	// terminally on THAT token would convict only if it matched. The
	// account's stored token must now be the sibling's.
	if account.RefreshToken != "rotated-by-sibling" {
		t.Errorf("sibling token not adopted: %q", account.RefreshToken)
	}
}

// state.json round-trips the pool; a missing file is an empty pool.
func TestThePoolRoundTripsThroughTheStateFile(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/state.json"
	pool := grok.NewPool(path)
	if len(pool.Accounts()) != 0 {
		t.Fatal("missing file must be an empty pool")
	}
	account := grok.Account{
		UID: "u1", AccessToken: "a", RefreshToken: "r", UserID: "uid-1",
		TeamID: "t9", Email: "e@x", Label: "L", Enabled: true,
		ExpiresAt: 123.5, AgentID: "ag", RefreshRevoked: true,
		RefreshRevokedAt: 456.0, RefreshError: "err", QuotaPausedUntil: 789,
		Quota: map[string]any{"available": true},
	}
	if err := pool.Upsert(account); err != nil {
		t.Fatalf("save: %v", err)
	}
	reloaded := grok.NewPool(path)
	rows := reloaded.Accounts()
	if len(rows) != 1 {
		t.Fatalf("rows: %d", len(rows))
	}
	got := rows[0]
	if got.RefreshToken != "r" || got.UserID != "uid-1" || got.TeamID != "t9" ||
		!got.RefreshRevoked || got.RefreshRevokedAt != 456.0 ||
		got.RefreshError != "err" || got.QuotaPausedUntil != 789 ||
		got.ExpiresAt != 123.5 {
		t.Errorf("round trip: %+v", got)
	}
}

// A fake monotonic clock for the cooldown gate.
var monoLock sync.Mutex
var monoNow float64 = 1_000_000

func monotonicNow() float64 {
	monoLock.Lock()
	defer monoLock.Unlock()
	monoNow += 1.0
	return monoNow
}
