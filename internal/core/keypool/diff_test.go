package keypool_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/keypool"
)

// TestDiffAgainstLegacy replays the exact operation sequence the legacy
// gateway ran (fixtures/module3_expected_keypool.json) and compares every
// acquire lane/wait plus the final snapshot. Skipped when the local-only
// fixture is absent.
func TestDiffAgainstLegacy(t *testing.T) {
	fixture := filepath.Join(repoRoot(), "fixtures", "module3_expected_keypool.json")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Skipf("legacy keypool fixture not present (local-only): %v", err)
	}
	var expected struct {
		Log []struct {
			Op      string   `json:"op"`
			Lane    *int     `json:"lane"`
			Wait    *float64 `json:"wait"`
			Tripped *bool    `json:"tripped"`
			To      *float64 `json:"to"`
		} `json:"log"`
		SnapshotKeys []map[string]any `json:"snapshot_keys"`
		Breaker      string           `json:"breaker"`
		Failures     int              `json:"failures"`
	}
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatalf("fixture decode: %v", err)
	}

	clock := &Clock{now: 1000.0}
	pool := keypool.NewKeyPool([]string{"a", "b", "c"}, 2, clock.call, 60.0, nil, "")

	check := func(i int, op string) {
		t.Helper()
		t.Fatalf("op %d (%s): diverged", i, op)
	}

	for i, step := range expected.Log {
		switch step.Op {
		case "acquire":
			r, wait, ok := pool.Acquire(nil)
			if step.Wait != nil {
				if ok || wait == nil || *wait != *step.Wait {
					t.Errorf("op %d acquire wait: ok=%v wait=%v, want %v", i, ok, wait, *step.Wait)
				}
				continue
			}
			if !ok || step.Lane == nil || r.Lane != *step.Lane {
				t.Errorf("op %d acquire lane: got %d, want %v", i, r.Lane, step.Lane)
			}
		case "advance":
			if step.To != nil {
				clock.advance(*step.To - clock.now)
			}
		case "penalize":
			pool.Penalize(keypool.Reservation{Lane: 1, Stamp: clock.now}, "rate_limit", nil, "")
		case "note_failure":
			tripped := pool.NoteFailure(nil)
			if step.Tripped != nil && tripped != *step.Tripped {
				t.Errorf("op %d note_failure: tripped=%v, want %v", i, tripped, *step.Tripped)
			}
		case "note_success":
			pool.NoteSuccess()
		case "release":
			pool.Release(keypool.Reservation{Lane: 0, Stamp: 1000.0})
		case "set_quota":
			zero := 0.0
			reset := keypool.UnixNow() + 3600
			pool.SetQuotaReading(2, &zero, &reset, "", "", nil)
		case "rebuild":
			pool.Rebuild([]string{"a", "b", "c", "d"}, 2, nil)
		case "configure":
			off := false
			pool.Configure(1, &off, nil, nil)
		default:
			check(i, step.Op)
		}
	}

	snap := pool.Snapshot()
	keys := snap["keys"].([]map[string]any)
	if len(keys) != len(expected.SnapshotKeys) {
		t.Fatalf("snapshot key count = %d, want %d", len(keys), len(expected.SnapshotKeys))
	}
	for i, want := range expected.SnapshotKeys {
		got := keys[i]
		if got["in_window"].(int) != int(want["in_window"].(float64)) {
			t.Errorf("key %d in_window = %v, want %v", i, got["in_window"], want["in_window"])
		}
		if got["enabled"].(bool) != want["enabled"].(bool) {
			t.Errorf("key %d enabled = %v, want %v", i, got["enabled"], want["enabled"])
		}
	}
	if snap["breaker"] != expected.Breaker {
		t.Errorf("breaker = %v, want %v", snap["breaker"], expected.Breaker)
	}
	if snap["failures_in_window"].(int) != expected.Failures {
		t.Errorf("failures = %v, want %v", snap["failures_in_window"], expected.Failures)
	}
}

func repoRoot() string {
	wd, err := os.Getwd()
	if err != nil {
		return "."
	}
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
