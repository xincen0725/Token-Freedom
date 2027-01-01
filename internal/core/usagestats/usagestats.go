// Package usagestats ports legacy console/usage_stats.py: the aggregates for
// the console's usage page computed in one pass over the ledger rows of the
// requested window (cards, series, per-model and per-account tables, credit
// history, calendar heatmap and percentiles).
//
// Definitions, same as the legacy module: a request counts once whether it
// succeeded or failed; completed means outcome == "completed";
// upstream_aborted is its own bucket (never added to failed); cache hit rate
// is cached_tokens / prompt_tokens and None when nothing reported a prompt;
// generation time is elapsed - ttft; speed is completion tokens per second of
// elapsed time.
package usagestats

import (
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Beijing is the fixed UTC+8 zone every human-facing stamp uses.
var Beijing = time.FixedZone("CST", 8*3600)

// RangeSpec is one range key's window: days back from today and whether the
// series buckets by hour.
type RangeSpec struct {
	Days   int
	Hourly bool
}

// Ranges mirrors legacy RANGES.
var Ranges = map[string]RangeSpec{
	"today": {0, true},
	"3d":    {2, true},
	"week":  {6, false},
	"month": {29, false},
	"30d":   {29, false},
	"all":   {3650, false},
}

func dayStart(moment time.Time) time.Time {
	local := moment.In(Beijing)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, Beijing)
}

// RangeStart is the local start of the requested window (legacy range_start).
func RangeStart(key string, now time.Time) time.Time {
	local := now.In(Beijing)
	if _, known := Ranges[key]; !known {
		key = "today"
	}
	switch key {
	case "week":
		weekday := (int(dayStart(local).Weekday()) + 6) % 7 // Monday = 0
		return dayStart(local).AddDate(0, 0, -weekday)
	case "month":
		return time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, Beijing)
	}
	return dayStart(local).AddDate(0, 0, -Ranges[key].Days)
}

// number mirrors legacy _number: float(value or 0), failures become 0.
func number(value any) float64 {
	switch typed := value.(type) {
	case nil:
		return 0
	case float64:
		return typed
	case int:
		if typed == 0 {
			return 0
		}
		return float64(typed)
	case int64:
		if typed == 0 {
			return 0
		}
		return float64(typed)
	case bool:
		if typed {
			return 1
		}
		return 0
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return 0
		}
		parsed, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return 0
		}
		return parsed
	}
	return 0
}

// pyRound rounds like Python's round(value, digits): the exact binary value is
// rounded to the nearest decimal with ties to even (strconv's formatter does
// exactly that, whereas math.Round rounds half away from zero).
func pyRound(value float64, digits int) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return value
	}
	text := strconv.FormatFloat(value, 'f', digits, 64)
	parsed, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return value
	}
	if parsed == 0 {
		return 0
	}
	return parsed
}

// strOr mirrors Python str(value or fallback).
func strOr(value any, fallback string) string {
	switch typed := value.(type) {
	case nil:
		return fallback
	case string:
		if typed == "" {
			return fallback
		}
		return typed
	case bool:
		if !typed {
			return fallback
		}
		return "True"
	case float64:
		if typed == 0 {
			return fallback
		}
		if typed == float64(int64(typed)) {
			return strconv.FormatInt(int64(typed), 10)
		}
		return strconv.FormatFloat(typed, 'f', -1, 64)
	}
	return ""
}

func percentile(values []float64, fraction float64) any {
	if len(values) == 0 {
		return nil
	}
	ordered := append([]float64{}, values...)
	sort.Float64s(ordered)
	index := int(fraction*float64(len(ordered))+0.999) - 1
	if index < 0 {
		index = 0
	}
	if index > len(ordered)-1 {
		index = len(ordered) - 1
	}
	return pyRound(ordered[index], 2)
}

func percentileBlock(values []float64) map[string]any {
	block := map[string]any{
		"p50": percentile(values, 0.50),
		"p90": percentile(values, 0.90),
		"p99": percentile(values, 0.99),
		"max": nil,
		"avg": nil,
	}
	if len(values) == 0 {
		return block
	}
	maximum := values[0]
	sum := 0.0
	for _, value := range values {
		if value > maximum {
			maximum = value
		}
		sum += value
	}
	block["max"] = pyRound(maximum, 2)
	block["avg"] = pyRound(sum/float64(len(values)), 2)
	return block
}

// BuildUsage is the legacy build_usage: one payload with every number the
// usage page renders. A zero now means time.Now().
func BuildUsage(rows []map[string]any, rangeKey string, now time.Time) map[string]any {
	if now.IsZero() {
		now = time.Now()
	}
	now = now.In(Beijing)
	key := rangeKey
	if _, known := Ranges[key]; !known {
		key = "today"
	}
	hourly := Ranges[key].Hourly
	start := RangeStart(key, now)
	since := float64(start.Unix())

	picked := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if row == nil {
			continue
		}
		if number(row["at"]) >= since {
			picked = append(picked, row)
		}
	}

	totals := map[string]any{
		"requests":          len(picked),
		"completed":         0,
		"failed":            0,
		"upstream_aborted":  0,
		"prompt_tokens":     0.0,
		"completion_tokens": 0.0,
		"total_tokens":      0.0,
		"cached_tokens":     0.0,
		"reasoning_tokens":  0.0,
		"credits":           0.0,
	}
	var latencies, ttfts, gens, speeds, cacheRatios []float64

	type bucketCount struct {
		requests float64
		tokens   float64
	}
	buckets := map[string]*bucketCount{}
	heat := map[string]*bucketCount{}
	getBucket := func(table map[string]*bucketCount, name string) *bucketCount {
		if table[name] == nil {
			table[name] = &bucketCount{}
		}
		return table[name]
	}

	type modelEntry struct {
		values  map[string]any
		elapsed []float64
		speeds  []float64
	}
	byModel := map[string]*modelEntry{}
	modelOrder := []string{}

	type accountEntry struct {
		values map[string]any
	}
	byAccount := map[string]*accountEntry{}
	accountOrder := []string{}

	creditRows := []map[string]any{}

	for _, row := range picked {
		outcome := strOr(row["outcome"], "")
		switch outcome {
		case "completed":
			totals["completed"] = totals["completed"].(int) + 1
		case "upstream_aborted":
			totals["upstream_aborted"] = totals["upstream_aborted"].(int) + 1
		default:
			totals["failed"] = totals["failed"].(int) + 1
		}
		prompt := number(row["prompt_tokens"])
		completion := number(row["completion_tokens"])
		total := number(row["total_tokens"])
		if total == 0 {
			total = prompt + completion
		}
		cached := number(row["cached_tokens"])
		credit := number(row["credit"])
		// A completed turn with real tokens that billed nothing is a free-model
		// turn; failures bill 0 too but carry no tokens.
		freeTier := credit <= 0 && outcome == "completed" && total > 0
		totals["prompt_tokens"] = totals["prompt_tokens"].(float64) + prompt
		totals["completion_tokens"] = totals["completion_tokens"].(float64) + completion
		totals["total_tokens"] = totals["total_tokens"].(float64) + total
		totals["cached_tokens"] = totals["cached_tokens"].(float64) + cached
		totals["reasoning_tokens"] = totals["reasoning_tokens"].(float64) + number(row["reasoning_tokens"])
		totals["credits"] = totals["credits"].(float64) + credit

		elapsed := number(row["elapsed_ms"])
		ttft := number(row["ttft_ms"])
		if elapsed > 0 {
			latencies = append(latencies, elapsed)
		}
		if ttft > 0 {
			ttfts = append(ttfts, ttft)
		}
		if elapsed > 0 && ttft > 0 && elapsed > ttft {
			gens = append(gens, elapsed-ttft)
		}
		speed := 0.0
		if elapsed > 0 && completion > 0 {
			speed = completion / (elapsed / 1000.0)
			speeds = append(speeds, speed)
		}
		if prompt > 0 {
			cacheRatios = append(cacheRatios, cached/prompt)
		}

		at := number(row["at"])
		sec, frac := math.Modf(at)
		stamp := time.Unix(int64(sec), int64(frac*1e9)).In(Beijing)
		bucketName := stamp.Format("2006-01-02")
		if hourly {
			bucketName = stamp.Format("2006-01-02 15:00")
		}
		bucketsEntry := getBucket(buckets, bucketName)
		bucketsEntry.requests++
		bucketsEntry.tokens += total

		day := stamp.Format("2006-01-02")
		heatEntry := getBucket(heat, day)
		heatEntry.requests++
		heatEntry.tokens += total

		model := strOr(row["model"], "-")
		modelRow := byModel[model]
		if modelRow == nil {
			modelRow = &modelEntry{
				values: map[string]any{
					"model":             model,
					"upstream_model":    strOr(row["upstream_model"], ""),
					"requests":          0,
					"prompt_tokens":     0.0,
					"completion_tokens": 0.0,
					"total_tokens":      0.0,
					"cached_tokens":     0.0,
					"credits":           0.0,
				},
			}
			byModel[model] = modelRow
			modelOrder = append(modelOrder, model)
		}
		mv := modelRow.values
		mv["requests"] = mv["requests"].(int) + 1
		mv["prompt_tokens"] = mv["prompt_tokens"].(float64) + prompt
		mv["completion_tokens"] = mv["completion_tokens"].(float64) + completion
		mv["total_tokens"] = mv["total_tokens"].(float64) + total
		mv["cached_tokens"] = mv["cached_tokens"].(float64) + cached
		mv["credits"] = mv["credits"].(float64) + credit
		if elapsed > 0 {
			modelRow.elapsed = append(modelRow.elapsed, elapsed)
		}
		if elapsed > 0 && completion > 0 {
			modelRow.speeds = append(modelRow.speeds, speed)
		}

		account := strOr(row["account"], "-")
		label := strOr(row["account_label"], "")
		accountRow := byAccount[account]
		if accountRow == nil {
			accountRow = &accountEntry{
				values: map[string]any{
					"account":       account,
					"label":         label,
					"requests":      0,
					"total_tokens":  0.0,
					"cached_tokens": 0.0,
				},
			}
			byAccount[account] = accountRow
			accountOrder = append(accountOrder, account)
		}
		av := accountRow.values
		if label != "" && av["label"].(string) == "" {
			av["label"] = label
		}
		av["requests"] = av["requests"].(int) + 1
		av["total_tokens"] = av["total_tokens"].(float64) + total
		av["cached_tokens"] = av["cached_tokens"].(float64) + cached

		// Free models bill 0 credits by design; a zero is a fact about the
		// model, so it is kept and flagged instead of filtered out.
		if credit > 0 || freeTier {
			shownAccount := account
			if label != "" {
				shownAccount = label
			}
			creditRows = append(creditRows, map[string]any{
				"at":           stamp.Format("2006-01-02 15:04:05"),
				"model":        model,
				"account":      shownAccount,
				"credit":       pyRound(credit, 4),
				"free":         credit <= 0,
				"total_tokens": int(total),
			})
		}
	}

	// Insertion order keeps the legacy dict order for ties in the later sorts.
	orderedModels := make([]*modelEntry, 0, len(modelOrder))
	for _, name := range modelOrder {
		orderedModels = append(orderedModels, byModel[name])
	}
	for _, entry := range orderedModels {
		values := entry.values
		avgLatency := any(nil)
		if len(entry.elapsed) > 0 {
			sum := 0.0
			for _, value := range entry.elapsed {
				sum += value
			}
			avgLatency = pyRound(sum/float64(len(entry.elapsed)), 1)
		}
		values["avg_latency_ms"] = avgLatency
		avgSpeed := any(nil)
		if len(entry.speeds) > 0 {
			sum := 0.0
			for _, value := range entry.speeds {
				sum += value
			}
			avgSpeed = pyRound(sum/float64(len(entry.speeds)), 1)
		}
		values["speed"] = avgSpeed
		hitRate := any(nil)
		if values["prompt_tokens"].(float64) > 0 {
			hitRate = pyRound(values["cached_tokens"].(float64)/values["prompt_tokens"].(float64), 4)
		}
		values["cache_hit_rate"] = hitRate
		for _, name := range []string{"prompt_tokens", "completion_tokens", "total_tokens", "cached_tokens", "credits"} {
			values[name] = pyRound(values[name].(float64), 2)
		}
	}

	series := []map[string]any{}
	cursor := start
	step := 24 * time.Hour
	if hourly {
		step = time.Hour
	}
	for !cursor.After(now) {
		label := cursor.Format("01-02")
		keyName := cursor.Format("2006-01-02")
		if hourly {
			label = cursor.Format("15:00")
			keyName = cursor.Format("2006-01-02 15:00")
		}
		requests, tokens := 0.0, 0.0
		if bucket := buckets[keyName]; bucket != nil {
			requests, tokens = bucket.requests, bucket.tokens
		}
		series = append(series, map[string]any{
			"t":        int(cursor.Unix()),
			"label":    label,
			"requests": int(requests),
			"tokens":   int(tokens),
		})
		cursor = cursor.Add(step)
	}

	heatmap := []map[string]any{}
	heatStart := dayStart(now).AddDate(0, 0, -364)
	today := dayStart(now)
	for day := heatStart; !day.After(today); day = day.AddDate(0, 0, 1) {
		name := day.Format("2006-01-02")
		requests, tokens := 0.0, 0.0
		if bucket := heat[name]; bucket != nil {
			requests, tokens = bucket.requests, bucket.tokens
		}
		heatmap = append(heatmap, map[string]any{
			"date":     name,
			"requests": int(requests),
			"tokens":   int(tokens),
		})
	}

	requests := totals["requests"].(int)
	completed := totals["completed"].(int)
	if requests > 0 {
		totals["success_rate"] = pyRound(float64(completed)/float64(requests), 4)
	} else {
		totals["success_rate"] = nil
	}
	totals["avg_latency_ms"] = avgOrNil(latencies, 1)
	totals["avg_ttft_ms"] = avgOrNil(ttfts, 1)
	totals["avg_speed"] = avgOrNil(speeds, 1)
	if len(cacheRatios) > 0 {
		sum := 0.0
		for _, value := range cacheRatios {
			sum += value
		}
		totals["cache_hit_rate"] = pyRound(sum/float64(len(cacheRatios)), 4)
	} else {
		totals["cache_hit_rate"] = nil
	}
	for _, name := range []string{"prompt_tokens", "completion_tokens", "total_tokens", "cached_tokens", "reasoning_tokens", "credits"} {
		totals[name] = pyRound(totals[name].(float64), 2)
	}

	sort.SliceStable(creditRows, func(i, j int) bool {
		return creditRows[i]["at"].(string) > creditRows[j]["at"].(string)
	})
	if len(creditRows) > 100 {
		creditRows = creditRows[:100]
	}

	byModelOut := make([]map[string]any, 0, len(orderedModels))
	for _, entry := range orderedModels {
		byModelOut = append(byModelOut, entry.values)
	}
	sort.SliceStable(byModelOut, func(i, j int) bool {
		return byModelOut[i]["total_tokens"].(float64) > byModelOut[j]["total_tokens"].(float64)
	})
	byAccountOut := make([]map[string]any, 0, len(accountOrder))
	for _, name := range accountOrder {
		byAccountOut = append(byAccountOut, byAccount[name].values)
	}
	sort.SliceStable(byAccountOut, func(i, j int) bool {
		return byAccountOut[i]["total_tokens"].(float64) > byAccountOut[j]["total_tokens"].(float64)
	})

	scaledCache := make([]float64, 0, len(cacheRatios))
	for _, value := range cacheRatios {
		scaledCache = append(scaledCache, value*100)
	}
	return map[string]any{
		"range":       key,
		"since":       start.Format("2006-01-02 15:04:05"),
		"updated_at":  now.Format("2006-01-02 15:04:05"),
		"totals":      totals,
		"series":      series,
		"by_model":    byModelOut,
		"by_account":  byAccountOut,
		"credit_rows": creditRows,
		"heatmap":     heatmap,
		"percentiles": map[string]any{
			"ttft":       percentileBlock(ttfts),
			"generation": percentileBlock(gens),
			"elapsed":    percentileBlock(latencies),
			"speed":      percentileBlock(speeds),
			"cache_hit":  percentileBlock(scaledCache),
		},
	}
}

func avgOrNil(values []float64, digits int) any {
	if len(values) == 0 {
		return nil
	}
	sum := 0.0
	for _, value := range values {
		sum += value
	}
	return pyRound(sum/float64(len(values)), digits)
}
