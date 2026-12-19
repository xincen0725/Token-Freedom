package scheduler_test

import (
	"encoding/json"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/scheduler"
)

// TestDiffAgainstLegacy replays the frozen NOW + inputs the legacy gateway
// scored (fixtures/module3_expected_scheduler.json) and compares every factor.
func TestDiffAgainstLegacy(t *testing.T) {
	fixture := filepath.Join(schedulerRepoRoot(), "fixtures", "module3_expected_scheduler.json")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Skipf("legacy scheduler fixture not present (local-only): %v", err)
	}
	var expected struct {
		Policy map[string]any `json:"policy"`
		Scores []struct {
			Account  string  `json:"account"`
			Quota    float64 `json:"quota"`
			Idle     float64 `json:"idle"`
			Success  float64 `json:"success"`
			Expiry   float64 `json:"expiry"`
			Inflight float64 `json:"inflight"`
			Total    float64 `json:"total"`
			Fallback bool    `json:"fallback"`
		} `json:"scores"`
	}
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatalf("fixture decode: %v", err)
	}

	policy := scheduler.DefaultCooldownPolicy()
	policyCases := map[string]any{
		"rate_limit":      ptrTime(NOW.Add(90 * time.Second)),
		"risk_control":    ptrTime(NOW.Add(600 * time.Second)),
		"network":         ptrTime(NOW.Add(30 * time.Second)),
		"protocol":        ptrTime(NOW.Add(60 * time.Second)),
		"upstream_5xx":    ptrTime(NOW.Add(60 * time.Second)),
		"client_error":    nil,
		"auth_expired":    nil,
		"quota_exhausted": ptrTime(time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)),
	}
	for class, want := range policyCases {
		got := policy.Until(class, NOW)
		wantTime, wantOK := want.(*time.Time)
		if !wantOK {
			if got != nil {
				t.Errorf("policy %s = %v, want nil", class, got)
			}
			continue
		}
		if got == nil || !got.Equal(*wantTime) {
			t.Errorf("policy %s = %v, want %v", class, got, wantTime)
		}
	}

	scorer := scheduler.NewAccountScorer(rand.New(rand.NewSource(7)))
	a1 := scheduler.ScoreInput{AccountID: "a1", QuotaRemainingRatio: 0.8, Weight: 1.5,
		HealthScore: 0.9, LastUsedAt: ptrTime(NOW.Add(-30 * time.Minute)),
		QuotaResetAt: ptrTime(NOW.Add(6 * time.Hour)), MaxInflight: 4}
	a2 := scheduler.ScoreInput{AccountID: "a2", QuotaRemainingRatio: 1.0, Weight: 1.0,
		HealthScore: 1.0, MaxInflight: 4}
	low := scheduler.ScoreInput{AccountID: "low", QuotaRemainingRatio: 0.1, Weight: 1.0,
		HealthScore: 0.5, MaxInflight: 4}
	inputs := []struct {
		in       scheduler.ScoreInput
		inflight int
	}{{a1, 1}, {a2, 0}, {low, 2}}

	for i, tc := range inputs {
		scored := scorer.Score(tc.in, NOW, tc.inflight)
		want := expected.Scores[i]
		if scored.AccountID != want.Account {
			t.Fatalf("score %d account = %s", i, scored.AccountID)
		}
		compare := map[string][2]float64{
			"quota":    {scored.Factors.Quota, want.Quota},
			"idle":     {scored.Factors.Idle, want.Idle},
			"success":  {scored.Factors.Success, want.Success},
			"expiry":   {scored.Factors.Expiry, want.Expiry},
			"inflight": {scored.Factors.Inflight, want.Inflight},
			"total":    {scored.Score(), want.Total},
		}
		for name, pair := range compare {
			if !approx(pair[0], pair[1], 1e-6) {
				t.Errorf("score %d %s: got %v, want %v", i, name, pair[0], pair[1])
			}
		}
	}
}

func schedulerRepoRoot() string {
	wd, _ := os.Getwd()
	for {
		if _, err := os.Stat(filepath.Join(wd, "go.mod")); err == nil {
			return wd
		}
		parent := filepath.Dir(wd)
		if parent == wd {
			return "."
		}
		wd = parent
	}
}
