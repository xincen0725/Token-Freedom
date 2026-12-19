package subscription_test

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/subscription"
)

const clashDoc = `
proxies:
  - name: 香港 01
    type: http
    server: 1.2.3.4
    port: 8080
    username: u
    password: p
  - name: 日本 socks
    type: socks5
    server: 5.6.7.8
    port: 1080
  - name: ss node
    type: ss
    server: 9.9.9.9
    port: 443
    cipher: aes-128-gcm
    password: secret
`

func TestClashYamlKeepsHTTPAndSocksAndReportsTheRest(t *testing.T) {
	result := subscription.ParseText(clashDoc, "")
	kinds := []string{}
	for _, e := range result.Usable() {
		kinds = append(kinds, e.Kind)
	}
	if strings.Join(kinds, ",") != "http,socks5" {
		t.Errorf("usable kinds = %v", kinds)
	}
	if result.Usable()[0].URL != "http://u:p@1.2.3.4:8080" {
		t.Errorf("http url = %q", result.Usable()[0].URL)
	}
	if result.Usable()[1].URL != "socks5://5.6.7.8:1080" {
		t.Errorf("socks url = %q", result.Usable()[1].URL)
	}
	if len(result.Skipped()) != 1 || result.Skipped()[0].Kind != "ss" {
		t.Errorf("skipped = %+v", result.Skipped())
	}
	if !strings.Contains(result.Skipped()[0].Reason, "本地转换器") {
		t.Errorf("reason = %q", result.Skipped()[0].Reason)
	}
}

func TestBase64ListOfShareLinks(t *testing.T) {
	body := "socks5://127.0.0.1:1080#local\nss://YWVzLTEyOC1nY206cGFzcw==@9.9.9.9:443#ss-node"
	encoded := base64.StdEncoding.EncodeToString([]byte(body))
	result := subscription.ParseText(encoded, "")
	if len(result.Usable()) != 1 || result.Usable()[0].Kind != "socks5" {
		t.Fatalf("usable = %+v", result.Usable())
	}
	if result.Usable()[0].Name != "local" {
		t.Errorf("name = %q", result.Usable()[0].Name)
	}
	if len(result.Skipped()) != 1 || result.Skipped()[0].Kind != "ss" {
		t.Errorf("skipped = %+v", result.Skipped())
	}
}

func TestShareLinkWithoutPaddingIsDecoded(t *testing.T) {
	body := "socks5://127.0.0.1:1080#x"
	encoded := base64.StdEncoding.EncodeToString([]byte(body))
	encoded = strings.TrimRight(encoded, "=")
	result := subscription.ParseText(encoded, "")
	if len(result.Usable()) == 0 || result.Usable()[0].Port != 1080 {
		t.Errorf("usable = %+v", result.Usable())
	}
}

func TestDirectProxiesAreParsedAsIs(t *testing.T) {
	result := subscription.ParseText("http://user:pass@10.0.0.1:3128\nsocks5h://10.0.0.2:1080", "")
	urls := []string{}
	for _, e := range result.Usable() {
		urls = append(urls, e.URL)
	}
	if strings.Join(urls, ",") != "http://user:pass@10.0.0.1:3128,socks5h://10.0.0.2:1080" {
		t.Errorf("urls = %v", urls)
	}
}

func TestForeignSchemesAreReportedNotDropped(t *testing.T) {
	result := subscription.ParseText("trojan://pass@example.com:443#tj", "")
	if len(result.Usable()) != 0 {
		t.Fatalf("usable = %+v", result.Usable())
	}
	if result.Skipped()[0].Kind != "trojan" || result.Skipped()[0].Host != "example.com" {
		t.Errorf("skipped = %+v", result.Skipped())
	}
	if !strings.Contains(result.Skipped()[0].Reason, "本地转换器") {
		t.Errorf("reason = %q", result.Skipped()[0].Reason)
	}
}

func TestVmessBase64BodyIsUnderstoodForTheReport(t *testing.T) {
	node, _ := json.Marshal(map[string]any{"add": "1.1.1.1", "port": 443, "id": "uuid"})
	encoded := base64.StdEncoding.EncodeToString(node)
	result := subscription.ParseText("vmess://"+encoded, "")
	if len(result.Skipped()) == 0 {
		t.Fatal("no entries")
	}
	if result.Skipped()[0].Host != "1.1.1.1" || result.Skipped()[0].Port != 443 {
		t.Errorf("skipped = %+v", result.Skipped())
	}
}

func TestEmptyAndGarbageAreErrorsNotEmptySuccess(t *testing.T) {
	if subscription.ParseText("", "").Error == "" {
		t.Error("empty must error")
	}
	if subscription.ParseText("这不是订阅", "").Error == "" {
		t.Error("garbage must error")
	}
	if subscription.ParseText("proxies: []", "").Error == "" {
		t.Error("empty proxies must error")
	}
}

func TestMalformedYAMLSaysSo(t *testing.T) {
	result := subscription.ParseText("proxies: [unclosed", "")
	if !strings.Contains(result.Error, "YAML") {
		t.Errorf("error = %q", result.Error)
	}
}

func TestSubscriptionURLIsToldApartFromADirectProxy(t *testing.T) {
	if !subscription.NeedsFetch("https://panel.example/api/v1/client/subscribe?token=x") {
		t.Error("subscription URL must need fetch")
	}
	if subscription.NeedsFetch("https://1.2.3.4:8443") {
		t.Error("bare https host:port must not need fetch")
	}
	if subscription.NeedsFetch("socks5://1.2.3.4:1080") {
		t.Error("socks proxy must not need fetch")
	}
	if !subscription.NeedsFetch("sub:https://1.2.3.4:8443") {
		t.Error("sub: prefix forces fetch")
	}
}

func TestSubPrefixIsStrippedForTheRequest(t *testing.T) {
	if got := subscription.SubscriptionTarget("sub:https://panel.example/sub"); got != "https://panel.example/sub" {
		t.Errorf("target = %q", got)
	}
}
