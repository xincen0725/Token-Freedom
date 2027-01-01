package tavily

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// UsageURL is Tavily's official account-usage endpoint (GET, Bearer key). A
// variable so tests can point it at a local server.
var UsageURL = "https://api.tavily.com/usage"

// UsageTimeout is the per-request budget for the usage panel read.
const UsageTimeout = 15.0

// KeyReading is one key's official reading. Ok=false means the read failed;
// Error carries the reason. Pointer fields keep the legacy null-vs-zero
// distinction: a missing or non-numeric figure is null, a reported 0 is 0.
type KeyReading struct {
	Masked        string
	Ok            bool
	Error         string
	Usage         *int
	Limit         *int
	SearchUsage   *int
	CrawlUsage    *int
	ExtractUsage  *int
	MapUsage      *int
	ResearchUsage *int
	Plan          string
	PlanUsage     *int
	PlanLimit     *int
	PaygoLimit    *int
}

// Remaining is the official limit minus usage, floored at zero; nil when
// either figure is missing.
func (r KeyReading) Remaining() *int {
	if r.Usage == nil || r.Limit == nil {
		return nil
	}
	value := *r.Limit - *r.Usage
	if value < 0 {
		value = 0
	}
	return &value
}

// AsDict is the JSON shape the console embeds under "official".
func (r KeyReading) AsDict() map[string]any {
	return map[string]any{
		"masked":         r.Masked,
		"ok":             r.Ok,
		"error":          r.Error,
		"usage":          optionalInt(r.Usage),
		"limit":          optionalInt(r.Limit),
		"remaining":      optionalInt(r.Remaining()),
		"search_usage":   optionalInt(r.SearchUsage),
		"crawl_usage":    optionalInt(r.CrawlUsage),
		"extract_usage":  optionalInt(r.ExtractUsage),
		"map_usage":      optionalInt(r.MapUsage),
		"research_usage": optionalInt(r.ResearchUsage),
		"plan":           r.Plan,
		"plan_usage":     optionalInt(r.PlanUsage),
		"plan_limit":     optionalInt(r.PlanLimit),
		"paygo_limit":    optionalInt(r.PaygoLimit),
	}
}

func optionalInt(value *int) any {
	if value == nil {
		return nil
	}
	return *value
}

// MaskKey is the console's masking rule, shared with KeyPool.Snapshot so the
// official column and the local column line up: 12 leading + "..." + last 4
// for keys longer than 20 characters, else the first 6 + "...".
func MaskKey(key string) string {
	runes := []rune(key)
	if len(runes) > 20 {
		return string(runes[:12]) + "..." + string(runes[len(runes)-4:])
	}
	head := runes
	if len(head) > 6 {
		head = head[:6]
	}
	return string(head) + "..."
}

// intOrNil mirrors legacy _int_or_none: only JSON numbers (and Python's bool
// subclass of int) convert; strings and null stay nil.
func intOrNil(value any) *int {
	switch typed := value.(type) {
	case float64:
		out := int(typed)
		return &out
	case int:
		out := typed
		return &out
	case int64:
		out := int(typed)
		return &out
	case bool:
		out := 0
		if typed {
			out = 1
		}
		return &out
	}
	return nil
}

// transportErrorName names a transport failure the way the legacy panel
// spelled httpx's exception class (网络失败：<name>). Go's net errors are
// mapped to the nearest httpx class: timeouts -> ReadTimeout, dial/DNS
// failures -> ConnectError, anything else -> TransportError.
func transportErrorName(err error) string {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "ReadTimeout"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "ReadTimeout"
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "ConnectError"
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return "ConnectError"
	}
	if errors.Is(err, context.Canceled) {
		return "ConnectError"
	}
	return "TransportError"
}

// ReadOne reads one key's official usage. Failures return Ok=false in the
// reading; nothing is raised.
func ReadOne(client *http.Client, key string) KeyReading {
	reading := KeyReading{Masked: MaskKey(key)}
	request, err := http.NewRequest(http.MethodGet, UsageURL, nil)
	if err != nil {
		reading.Error = "网络失败：" + transportErrorName(err)
		return reading
	}
	request.Header.Set("Authorization", "Bearer "+key)
	response, err := client.Do(request)
	if err != nil {
		reading.Error = "网络失败：" + transportErrorName(err)
		return reading
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized {
		reading.Error = "401 无效或已撤销"
		return reading
	}
	if response.StatusCode != http.StatusOK {
		reading.Error = fmt.Sprintf("HTTP %d", response.StatusCode)
		return reading
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		reading.Error = "网络失败：" + transportErrorName(err)
		return reading
	}
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		reading.Error = "返回不是 JSON"
		return reading
	}
	object, ok := payload.(map[string]any)
	if !ok {
		reading.Error = "返回结构不认识"
		return reading
	}
	perKey, ok := object["key"].(map[string]any)
	if !ok {
		reading.Error = "返回里没有 key 段"
		return reading
	}
	reading.Ok = true
	reading.Usage = intOrNil(perKey["usage"])
	reading.Limit = intOrNil(perKey["limit"])
	reading.SearchUsage = intOrNil(perKey["search_usage"])
	reading.CrawlUsage = intOrNil(perKey["crawl_usage"])
	reading.ExtractUsage = intOrNil(perKey["extract_usage"])
	reading.MapUsage = intOrNil(perKey["map_usage"])
	reading.ResearchUsage = intOrNil(perKey["research_usage"])
	if account, ok := object["account"].(map[string]any); ok {
		if value := account["current_plan"]; pyTruthy(value) {
			reading.Plan = pyStr(value)
		}
		reading.PlanUsage = intOrNil(account["plan_usage"])
		reading.PlanLimit = intOrNil(account["plan_limit"])
		reading.PaygoLimit = intOrNil(account["paygo_limit"])
	}
	return reading
}

// ReadAll reads every key concurrently and returns the readings in the same
// order as keys, so the console columns line up with the local counters.
func ReadAll(keys []string) []KeyReading {
	readings := make([]KeyReading, len(keys))
	if len(keys) == 0 {
		return readings
	}
	client := &http.Client{Timeout: time.Duration(UsageTimeout * float64(time.Second))}
	var wait sync.WaitGroup
	for index, key := range keys {
		wait.Add(1)
		go func(index int, key string) {
			defer wait.Done()
			readings[index] = ReadOne(client, key)
		}(index, key)
	}
	wait.Wait()
	return readings
}

func readKeyFile() ([]byte, error) {
	return os.ReadFile(KeyFile())
}

// LoadNotes returns the operator's {key: note} labels from the key file
// (legacy tavily_search.load_notes): display-only, trimmed, 120 characters at
// most, empty notes and blank keys dropped.
func LoadNotes() map[string]string {
	notes := map[string]string{}
	raw, err := readKeyFile()
	if err != nil {
		return notes
	}
	var data any
	if err := json.Unmarshal(raw, &data); err != nil {
		return notes
	}
	object, ok := data.(map[string]any)
	if !ok {
		return notes
	}
	rows, ok := object["notes"].(map[string]any)
	if !ok {
		return notes
	}
	for key, note := range rows {
		text := strings.TrimSpace(noteValue(note))
		runes := []rune(text)
		if len(runes) > 120 {
			text = string(runes[:120])
		}
		name := strings.TrimSpace(key)
		if name != "" && text != "" {
			notes[name] = text
		}
	}
	return notes
}

// noteValue mirrors Python's str(note or ""): falsy values become "".
func noteValue(value any) string {
	if !pyTruthy(value) {
		return ""
	}
	return pyStr(value)
}
