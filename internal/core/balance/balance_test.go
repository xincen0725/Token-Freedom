package balance

import (
	"testing"
	"time"
)

func fixedNow(hour, minute int) func() float64 {
	instant := time.Date(2026, 12, 18, hour, minute, 0, 0, time.Local)
	return func() float64 { return float64(instant.Unix()) }
}

func freshReading(now float64, remaining float64, resetsAt float64) *Reading {
	return &Reading{Remaining: remaining, ResetsAt: resetsAt, At: now}
}

func TestHasBalanceAPI(t *testing.T) {
	registry := Registry{"modelscope-intl": {Daily: true}}
	if !registry.HasBalanceAPI("modelscope-intl") {
		t.Fatal("declared provider not recognised")
	}
	if registry.HasBalanceAPI("unknown") {
		t.Fatal("undeclared provider must answer false")
	}
}

func TestParkPositiveReadingWritesThrough(t *testing.T) {
	registry := Registry{"p": {Daily: true}}
	now := fixedNow(10, 30)
	reading := freshReading(now(), 5.0, 0)
	reading.Unit, reading.Label, reading.Limit, reading.HasLimit = "magic", "魔粒", 100, true
	updates := registry.ParkSpentReadings("p", 1, func(providerID string, keyIndex int) *Reading {
		return reading
	}, now)
	if len(updates) != 1 {
		t.Fatalf("updates = %+v", updates)
	}
	update := updates[0]
	if update.Lane != 0 || update.Remaining == nil || *update.Remaining != 5.0 {
		t.Fatalf("lane payload wrong: %+v", update)
	}
	if update.ResetAt != nil {
		t.Fatalf("positive reading must carry no reset stamp: %+v", update)
	}
	if update.Unit != "magic" || update.Label != "魔粒" || update.Limit == nil || *update.Limit != 100 {
		t.Fatalf("unit/label/limit lost: %+v", update)
	}
}

func TestParkZeroWithFutureStampUsesTheStamp(t *testing.T) {
	registry := Registry{"p": {}}
	now := fixedNow(10, 30)
	stamp := now() + 3600
	updates := registry.ParkSpentReadings("p", 1, func(providerID string, keyIndex int) *Reading {
		return freshReading(now(), 0, stamp)
	}, now)
	if len(updates) != 1 || updates[0].ResetAt == nil || *updates[0].ResetAt != stamp {
		t.Fatalf("updates = %+v", updates)
	}
	if updates[0].Remaining == nil || *updates[0].Remaining != 0 {
		t.Fatalf("zero not zero: %+v", updates[0])
	}
}

func TestParkZeroWithoutStampFallsToMidnightWhenDaily(t *testing.T) {
	registry := Registry{"p": {Daily: true}}
	now := fixedNow(10, 30) // 13.5 h to midnight
	updates := registry.ParkSpentReadings("p", 1, func(providerID string, keyIndex int) *Reading {
		return freshReading(now(), 0, 0)
	}, now)
	if len(updates) != 1 || updates[0].ResetAt == nil {
		t.Fatalf("updates = %+v", updates)
	}
	if got, want := *updates[0].ResetAt-now(), 13.5*3600.0; got != want {
		t.Fatalf("midnight wait = %v, want %v", got, want)
	}
}

func TestParkZeroWithoutDailySkipsTheLane(t *testing.T) {
	registry := Registry{"p": {}}
	now := fixedNow(10, 30)
	updates := registry.ParkSpentReadings("p", 1, func(providerID string, keyIndex int) *Reading {
		return freshReading(now(), 0, 0)
	}, now)
	if len(updates) != 0 {
		t.Fatalf("non-daily zero must not park: %+v", updates)
	}
}

func TestParkSkipsUnknownProvider(t *testing.T) {
	registry := Registry{}
	now := fixedNow(10, 30)
	called := false
	updates := registry.ParkSpentReadings("nope", 1, func(providerID string, keyIndex int) *Reading {
		called = true
		return nil
	}, now)
	if len(updates) != 0 || called {
		t.Fatalf("unknown provider consulted: updates=%+v called=%v", updates, called)
	}
}

func TestSpentForStaleReadingIsNotEvidence(t *testing.T) {
	registry := Registry{"p": {Daily: true}}
	now := fixedNow(10, 30)
	stale := freshReading(now()-48*3600, 0, 0)
	updates := registry.ParkSpentReadings("p", 1, func(providerID string, keyIndex int) *Reading {
		return stale
	}, now)
	if len(updates) != 0 {
		t.Fatalf("stale reading parked: %+v", updates)
	}
}
