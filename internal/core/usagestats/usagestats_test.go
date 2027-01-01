package usagestats_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/usagestats"
)

func normalize(t *testing.T, value any) any {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return out
}

// TestBuildUsageMatchesLegacyGolden replays the frozen ledger fixture through
// BuildUsage and compares every payload field against the output of the real
// legacy console.usage_stats.build_usage (testdata/legacy_usage_golden.json,
// generated from the Python module for now=2027-01-01 12:34:56+08:00).
func TestBuildUsageMatchesLegacyGolden(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "legacy_usage_golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Now   string                    `json:"now"`
		Rows  []map[string]any          `json:"rows"`
		Range map[string]map[string]any `json:"ranges"`
		All   map[string]any            `json:"all_summary"`
		Heat  []map[string]any          `json:"heatmap_today"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("golden decode: %v", err)
	}
	now, err := time.Parse(time.RFC3339, golden.Now)
	if err != nil {
		t.Fatal(err)
	}
	for key, expected := range golden.Range {
		t.Run(key, func(t *testing.T) {
			got := normalize(t, usagestats.BuildUsage(golden.Rows, key, now)).(map[string]any)
			want := normalize(t, expected).(map[string]any)
			for _, field := range []string{"range", "since", "updated_at", "totals", "series", "by_model", "by_account", "credit_rows", "percentiles"} {
				if !reflect.DeepEqual(got[field], want[field]) {
					t.Errorf("%s differs:\n got: %#v\nwant: %#v", field, got[field], want[field])
				}
			}
			if _, present := got["quota"]; present {
				t.Error("BuildUsage must not invent a quota block (the route adds it)")
			}
		})
	}
	t.Run("heatmap", func(t *testing.T) {
		payload := usagestats.BuildUsage(golden.Rows, "today", now)
		got := normalize(t, payload["heatmap"])
		want := normalize(t, golden.Heat)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("heatmap differs: got %d entries, want %d", len(got.([]any)), len(want.([]any)))
		}
	})
	t.Run("all", func(t *testing.T) {
		payload := usagestats.BuildUsage(golden.Rows, "all", now)
		got := normalize(t, map[string]any{
			"range": payload["range"], "since": payload["since"], "totals": payload["totals"],
			"by_model": payload["by_model"], "by_account": payload["by_account"],
			"credit_rows": payload["credit_rows"], "percentiles": payload["percentiles"],
		}).(map[string]any)
		want := normalize(t, map[string]any{
			"range": golden.All["range"], "since": golden.All["since"], "totals": golden.All["totals"],
			"by_model": golden.All["by_model"], "by_account": golden.All["by_account"],
			"credit_rows": golden.All["credit_rows"], "percentiles": golden.All["percentiles"],
		}).(map[string]any)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("all summary differs:\n got: %#v\nwant: %#v", got, want)
		}
		series := payload["series"].([]map[string]any)
		if len(series) != int(golden.All["series_len"].(float64)) {
			t.Errorf("all series len = %d, want %v", len(series), golden.All["series_len"])
		}
		if !reflect.DeepEqual(normalize(t, series[0]), normalize(t, golden.All["series_first"])) ||
			!reflect.DeepEqual(normalize(t, series[len(series)-1]), normalize(t, golden.All["series_last"])) {
			t.Errorf("all series endpoints differ: %v … %v", series[0], series[len(series)-1])
		}
		if heat, _ := payload["heatmap"].([]map[string]any); len(heat) != int(golden.All["heatmap_len"].(float64)) {
			t.Errorf("all heatmap len = %d, want %v", len(heat), golden.All["heatmap_len"])
		}
	})
}

// RangeStart: local (UTC+8) midnight boundaries; week starts Monday; month
// starts on the 1st; unknown keys fall back to today.
func TestRangeStartBoundaries(t *testing.T) {
	now := time.Date(2027, 1, 15, 10, 30, 0, 0, usagestats.Beijing) // Friday
	cases := []struct {
		key  string
		want time.Time
	}{
		{"today", time.Date(2027, 1, 15, 0, 0, 0, 0, usagestats.Beijing)},
		{"3d", time.Date(2027, 1, 13, 0, 0, 0, 0, usagestats.Beijing)},
		{"week", time.Date(2027, 1, 11, 0, 0, 0, 0, usagestats.Beijing)}, // Monday
		{"month", time.Date(2027, 1, 1, 0, 0, 0, 0, usagestats.Beijing)},
		{"30d", time.Date(2026, 12, 17, 0, 0, 0, 0, usagestats.Beijing)},
		{"all", time.Date(2017, 1, 17, 0, 0, 0, 0, usagestats.Beijing)},
		{"bogus", time.Date(2027, 1, 15, 0, 0, 0, 0, usagestats.Beijing)},
	}
	for _, tc := range cases {
		if got := usagestats.RangeStart(tc.key, now); !got.Equal(tc.want) {
			t.Errorf("RangeStart(%q) = %s, want %s", tc.key, got.Format(time.RFC3339), tc.want.Format(time.RFC3339))
		}
	}
	// 2027-01-03 is a Sunday: its week began on Monday 2026-12-28.
	sunday := time.Date(2027, 1, 3, 23, 59, 0, 0, usagestats.Beijing)
	if got := usagestats.RangeStart("week", sunday); !got.Equal(time.Date(2026, 12, 28, 0, 0, 0, 0, usagestats.Beijing)) {
		t.Errorf("Sunday week start = %s", got.Format(time.RFC3339))
	}
	// A UTC instant is converted to Beijing before the day boundary is taken:
	// 2027-01-01 16:30 UTC is already 2027-01-02 00:30 in Beijing.
	utc := time.Date(2027, 1, 1, 16, 30, 0, 0, time.UTC)
	if got := usagestats.RangeStart("today", utc); !got.Equal(time.Date(2027, 1, 2, 0, 0, 0, 0, usagestats.Beijing)) {
		t.Errorf("UTC-converted today start = %s", got.Format(time.RFC3339))
	}
}

// An empty ledger still yields every section (nil slices become empty arrays,
// ratios without samples are null), and a zero now is accepted.
func TestBuildUsageEmptyLedgerShape(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, usagestats.Beijing)
	payload := usagestats.BuildUsage(nil, "today", now)
	totals := payload["totals"].(map[string]any)
	if totals["requests"].(int) != 0 || totals["success_rate"] != nil || totals["avg_latency_ms"] != nil ||
		totals["avg_ttft_ms"] != nil || totals["avg_speed"] != nil || totals["cache_hit_rate"] != nil {
		t.Fatalf("empty totals = %#v", totals)
	}
	if series := payload["series"].([]map[string]any); len(series) != 13 || series[0]["label"] != "00:00" || series[12]["label"] != "12:00" {
		t.Fatalf("empty series = %d entries", len(series))
	}
	if heat := payload["heatmap"].([]map[string]any); len(heat) != 365 {
		t.Fatalf("heatmap len = %d", len(heat))
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	_ = json.Unmarshal(raw, &decoded)
	for _, field := range []string{"series", "by_model", "by_account", "credit_rows", "heatmap"} {
		if _, ok := decoded[field].([]any); !ok {
			t.Errorf("%s marshals to %T, want JSON array", field, decoded[field])
		}
	}
	percentiles := decoded["percentiles"].(map[string]any)
	if percentiles["ttft"].(map[string]any)["p50"] != nil || percentiles["speed"].(map[string]any)["max"] != nil {
		t.Errorf("empty percentiles = %#v", percentiles)
	}
	// Zero now falls back to the wall clock without panicking.
	if got := usagestats.BuildUsage(nil, "week", time.Time{}); got["range"] != "week" {
		t.Errorf("zero-now payload range = %v", got["range"])
	}
}
