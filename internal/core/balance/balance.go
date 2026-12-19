// Package balance ports the daily_allowance surface the sidecar's key-parking
// path reads (legacy providers/daily_allowance.py: has_balance_api,
// spent_for, cached_reading, forget). The cache and the registry are
// injectable seams; the wiring layer plugs the real disk cache and the
// platform table.
package balance

import "time"

// DailyOnly declares that a zero reading parks a key until next local
// midnight. Providers with a real resets_at stamp never need it.
type DailyOnly interface {
	DailyReset() bool
}

// DailySpec is the static registry entry for one provider.
type DailySpec struct {
	Daily bool
}

// DailyReset implements DailyOnly.
func (d DailySpec) DailyReset() bool { return d.Daily }

// Registry maps provider id -> its daily-reset declaration. A provider not
// in the registry has no balance endpoint worth asking.
type Registry map[string]DailySpec

// HasBalanceAPI reports whether this provider has a balance endpoint.
func (r Registry) HasBalanceAPI(providerID string) bool {
	_, found := r[providerID]
	return found
}

// DailyDecider answers the reset behaviour for one provider id.
func (r Registry) DailyDecider(providerID string) (DailyOnly, bool) {
	spec, found := r[providerID]
	return spec, found
}

// Reading is one cached balance record, the shape
// daily_allowance.cached_reading returns.
type Reading struct {
	Remaining float64
	// ResetsAt is the stamp the reading names, in Unix seconds; 0 = none.
	ResetsAt float64
	Unit     string
	Label    string
	Limit    float64
	HasLimit bool
	// At is when the reading was taken, Unix seconds; used for staleness.
	At float64
}

// Reader fetches the cached reading for (provider, key index).
type Reader func(providerID string, keyIndex int) *Reading

// Forgetter drops a provider's cached readings (used after a spend).
type Forgetter func(providerID string)

// StaleAfter is how old a reading may be before it stops being evidence.
const StaleAfter = 86400.0

// spentFor answers the park length in seconds for a spent key, mirroring
// legacy spent_for: stale readings are not evidence; a zero with a future
// stamp parks until that stamp; a zero with no (or past) stamp falls back
// to the next local midnight when the platform declares daily resets;
// otherwise no park.
func spentFor(spec DailyOnly, reading *Reading, now func() float64) float64 {
	if reading == nil {
		return 0
	}
	instant := now()
	if instant-reading.At > StaleAfter {
		return 0
	}
	if reading.Remaining > 0 {
		return 0
	}
	if reading.ResetsAt > instant {
		return reading.ResetsAt - instant
	}
	if spec != nil && spec.DailyReset() {
		return max(1.0, nextMidnightUnix(instant)-instant)
	}
	return 0
}

// ParkSpentReadings feeds every cached reading into the pool's unified
// quota state, exactly like legacy _park_spent_keys: a positive reading
// writes it through for the console; a zero reading parks the lane (via
// stamp) unless the reading names no future reset and the platform does not
// reset daily. Returns the per-lane quota updates.
func (r Registry) ParkSpentReadings(
	providerID string,
	count int,
	reader Reader,
	now func() float64,
) []QuotaUpdate {
	out := make([]QuotaUpdate, 0, count)
	_, hasAPI := r[providerID]
	if !hasAPI {
		return out
	}
	for index := 0; index < count; index++ {
		reading := reader(providerID, index)
		if reading == nil {
			continue
		}
		if reading.Remaining > 0 {
			out = append(out, QuotaUpdate{
				Lane:      index,
				Remaining: &reading.Remaining,
				ResetAt:   positivePtr(reading.ResetsAt),
				Unit:      reading.Unit,
				Label:     reading.Label,
				Limit:     limitPtr(reading),
			})
			continue
		}
		wait := spentFor(r.DailyDeciderSafe(providerID), reading, now)
		instant := now()
		stamp := reading.ResetsAt
		if stamp <= instant {
			if wait > 0 {
				stamp = instant + wait
			} else {
				continue
			}
		}
		zero := 0.0
		out = append(out, QuotaUpdate{
			Lane:      index,
			Remaining: &zero,
			ResetAt:   &stamp,
			Unit:      reading.Unit,
			Label:     reading.Label,
			Limit:     limitPtr(reading),
		})
	}
	return out
}

// QuotaUpdate is one lane's quota-state change.
type QuotaUpdate struct {
	Lane      int
	Remaining *float64
	ResetAt   *float64
	Unit      string
	Label     string
	Limit     *float64
}

// DailyDeciderSafe returns the daily declaration or a never-daily spec.
func (r Registry) DailyDeciderSafe(providerID string) DailyOnly {
	spec, found := r[providerID]
	if !found {
		return DailySpec{}
	}
	return spec
}

// NextMidnightUnix returns the next local midnight after a Unix instant.
func NextMidnightUnix(instant float64) float64 {
	return nextMidnightUnix(instant)
}

func nextMidnightUnix(instant float64) float64 {
	t := time.Unix(int64(instant), 0)
	midnight := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
	return float64(midnight.Add(24 * time.Hour).Unix())
}

func positivePtr(value float64) *float64 {
	if value <= 0 {
		return nil
	}
	return &value
}

func limitPtr(reading *Reading) *float64 {
	if !reading.HasLimit {
		return nil
	}
	return &reading.Limit
}

func max(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
