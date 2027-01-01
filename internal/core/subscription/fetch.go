package subscription

import (
	"fmt"
	"io"
	"net/http"
	"time"
)

// FetchUserAgent is the UA most panels switch format on; Clash yields the
// richest node list (legacy subscription.fetch headers).
const FetchUserAgent = "clash.meta/1.18.0 mihomo/1.18.0"

// DefaultFetchTimeout is the legacy fetch default (seconds).
const DefaultFetchTimeout = 20.0

// Fetch downloads a subscription and parses it (legacy subscription.fetch):
// the "sub:" prefix is stripped, the environment proxy is ignored (the exit
// belongs to the slot, not the host), redirects are followed, a transport
// failure or status >= 400 reports "下载失败：…" in Result.Error. The legacy
// signature accepts proxy but never passes it to the HTTP client; this port
// keeps the parameter and the same behaviour.
func Fetch(target string, timeout float64, proxy string) Result {
	_ = proxy
	raw := SubscriptionTarget(target)
	if timeout <= 0 {
		timeout = DefaultFetchTimeout
	}
	transport := &http.Transport{Proxy: nil}
	client := &http.Client{
		Transport: transport,
		Timeout:   time.Duration(timeout * float64(time.Second)),
	}
	request, err := http.NewRequest(http.MethodGet, raw, nil)
	if err != nil {
		return Result{Source: raw, Error: "下载失败：" + err.Error()}
	}
	request.Header.Set("User-Agent", FetchUserAgent)
	request.Header.Set("Accept", "*/*")
	response, err := client.Do(request)
	if err != nil {
		return Result{Source: raw, Error: "下载失败：" + err.Error()}
	}
	defer response.Body.Close()
	if response.StatusCode >= 400 {
		return Result{Source: raw, Error: fmt.Sprintf("下载失败：HTTP %d", response.StatusCode)}
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	if err != nil {
		return Result{Source: raw, Error: "下载失败：" + err.Error()}
	}
	return ParseText(string(body), raw)
}
