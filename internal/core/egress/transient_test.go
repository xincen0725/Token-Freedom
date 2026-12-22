// Package egress — P8 egress-backoff tests. The first three cases are the
// legacy test_vendor.py egress_backoff case (lines 30-36) plus the ladder
// and reset disciplines spelled out in wb_egress.py.
package egress_test

import (
	"sync"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/egress"
)

// The legacy case: a jitter returns a positive wait, the streak counts it,
// and a success clears the streak.
func TestEgressBackoffAndReset(t *testing.T) {
	egress.ResetBackoff()
	first := egress.NoteTransient("egress-a", nil)
	if first <= 0 {
		t.Fatalf("first wait = %v, want positive", first)
	}
	if got := egress.Streak("egress-a", nil); got != 1 {
		t.Fatalf("streak = %d, want 1", got)
	}
	egress.NoteSuccess("egress-a")
	if got := egress.Streak("egress-a", nil); got != 0 {
		t.Fatalf("streak = %d, want 0 after success", got)
	}
	egress.ResetBackoff()
}

// The ladder doubles from one second and caps at fifteen; the jitter is a
// 0.75–1.25 ratio on top.
func TestTheBackoffLadderDoublesAndCaps(t *testing.T) {
	want := []float64{1, 2, 4, 8, 15, 15}
	for index, expected := range want {
		got := egress.TransientBackoff(index + 1)
		if got != expected {
			t.Fatalf("streak %d → %v, want %v", index+1, got, expected)
		}
	}
	// Legacy max(0, int(streak) - 1): zero and negatives behave as streak 1.
	if got := egress.TransientBackoff(0); got != 1 {
		t.Fatalf("streak 0 → %v, want 1", got)
	}
	if got := egress.TransientBackoff(-5); got != 1 {
		t.Fatalf("streak -5 → %v, want 1", got)
	}
	// A huge streak is clamped at step 20 before the shift, so it never
	// overflows.
	if got := egress.TransientBackoff(1_000); got != egress.EgressBackoffMax {
		t.Fatalf("streak 1000 → %v, want the ceiling", got)
	}
}

// The jitter keeps the wait inside [0.75, 1.25] × base.
func TestTheJitterStaysWithinItsRatio(t *testing.T) {
	for range 50 {
		got := egress.JitterRatio(4)
		if got < 4*egress.EgressJitterLow || got > 4*egress.EgressJitterHigh {
			t.Fatalf("jittered wait %v left [3, 5]", got)
		}
	}
}

// An injected jitter and clock make the tracker fully deterministic.
func TestAnInjectedJitterAndClockAreUsed(t *testing.T) {
	tracker := egress.NewEgressBackoff()
	tracker.Jitter = func(wait float64) float64 { return wait }
	now := 1_000.0
	tracker.Now = func() float64 { return now }
	if got := tracker.NoteTransient("egress-a", nil); got != 1 {
		t.Fatalf("first wait = %v, want 1", got)
	}
	if got := tracker.NoteTransient("egress-a", nil); got != 2 {
		t.Fatalf("second wait = %v, want 2", got)
	}
	if got := tracker.Streak("egress-a", nil); got != 2 {
		t.Fatalf("streak = %d, want 2", got)
	}
	// After the reset window a new round starts at one second.
	now += egress.EgressStreakReset + 1
	if got := tracker.NoteTransient("egress-a", nil); got != 1 {
		t.Fatalf("after the reset window: %v, want 1", got)
	}
	if got := tracker.Streak("egress-a", nil); got != 1 {
		t.Fatalf("streak = %d, want 1", got)
	}
}

// The state is per exit: one exit's streak must not pause another.
func TestTheStateIsPerExit(t *testing.T) {
	tracker := egress.NewEgressBackoff()
	tracker.Jitter = func(wait float64) float64 { return wait }
	tracker.Now = func() float64 { return 1_000 }
	tracker.NoteTransient("egress-a", nil)
	tracker.NoteTransient("egress-a", nil)
	if got := tracker.Streak("egress-b", nil); got != 0 {
		t.Fatalf("a foreign exit's streak = %d, want 0", got)
	}
	if got := tracker.NoteTransient("egress-b", nil); got != 1 {
		t.Fatalf("a foreign exit's first wait = %v, want 1", got)
	}
}

// Two exits jittering at once keep independent streaks and laps.
func TestConcurrentExitsStayIndependent(t *testing.T) {
	tracker := egress.NewEgressBackoff()
	tracker.Jitter = func(wait float64) float64 { return wait }
	var wg sync.WaitGroup
	for index := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			key := "egress-a"
			if worker%2 == 1 {
				key = "egress-b"
			}
			for range 3 {
				tracker.NoteTransient(key, nil)
			}
		}(index)
	}
	wg.Wait()
	if got := tracker.Streak("egress-a", nil); got != 12 {
		t.Fatalf("streak a = %d, want 12", got)
	}
	if got := tracker.Streak("egress-b", nil); got != 12 {
		t.Fatalf("streak b = %d, want 12", got)
	}
}
