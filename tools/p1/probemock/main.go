// Command probemock verifies the old gateway's mock switch is reachable and
// prints the P1 fault-scenario table it pairs with. Read-only: no state
// changes on either side.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

var faultScenarios = []string{
	"timeout", "400", "401", "402", "403", "404", "422", "429", "500", "503",
	"malformed_sse", "broken_stream",
}

func main() {
	url := flag.String("url", "http://127.0.0.1:8800/health", "old gateway health URL")
	timeout := flag.Duration("timeout", 5*time.Second, "request timeout")
	flag.Parse()

	resp, err := (&http.Client{Timeout: *timeout}).Get(*url)
	if err != nil {
		fmt.Fprintf(os.Stderr, "old gateway unreachable: %s (%v)\n", *url, err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		fmt.Fprintf(os.Stderr, "read health body: %v\n", err)
		os.Exit(1)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		fmt.Fprintf(os.Stderr, "health body is not JSON: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("old gateway reached: status=%d mock_upstream=%v\n", resp.StatusCode, payload["mock_upstream"])
	fmt.Printf("fault scenarios declared (%d): %v\n", len(faultScenarios), faultScenarios)
}
