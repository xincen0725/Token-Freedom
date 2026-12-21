// Package minimax — P7 device-flow slice: the console login state
// machine (legacy providers/minimax_native.py lines 1708-1802).
package minimax

import (
	"fmt"
	"time"
)

// LoginHandle is the poll handle the console keeps between start and
// poll.
type LoginHandle struct {
	DeviceCode string
	Verifier   string
	Site       string
	EgressID   string
	Proxy      string
}

// LoginStartResult is the device flow payload shown to the operator.
type LoginStartResult struct {
	Kind      string
	URL       string
	UserCode  string
	Handle    LoginHandle
	Interval  float64
	ExpiresIn float64
	Message   string
}

// DeviceFlowStarter is the start_device_flow seam.
type DeviceFlowStarter interface {
	StartDeviceFlow(site, proxy string) (map[string]any, *RefreshError)
}

// LoginStart begins the device authorization. The console shows the
// code; the operator types it into the browser page; LoginPoll redeems.
func LoginStart(starter DeviceFlowStarter, site, egressID, proxy string) (*LoginStartResult, error) {
	payload, upErr := starter.StartDeviceFlow(site, proxy)
	if upErr != nil {
		return nil, fmt.Errorf("device code failed: %s", upErr.Message)
	}
	deviceCode := stringOfValue(payload["device_code"])
	userCode := stringOfValue(payload["user_code"])
	verify := firstNonEmpty(
		stringOfValue(payload["verification_uri_complete"]),
		stringOfValue(payload["verification_uri"]),
	)
	if deviceCode == "" || userCode == "" {
		return nil, fmt.Errorf("MiniMax 设备授权未返回 device_code / user_code")
	}
	interval := 3.0
	if number, ok := numberOf(payload["interval"]); ok && number > 0 {
		interval = number
	}
	expiresIn := 300.0
	if number, ok := numberOf(payload["expires_in"]); ok && number > 0 {
		expiresIn = number
	}
	return &LoginStartResult{
		Kind:     "device",
		URL:      verify,
		UserCode: userCode,
		Handle: LoginHandle{
			DeviceCode: deviceCode,
			Verifier:   stringOfValue(payload["codeVerifier"]),
			Site:       site,
			EgressID:   egressID,
			Proxy:      proxy,
		},
		Interval:  interval,
		ExpiresIn: expiresIn,
		Message:   "在浏览器打开链接并输入验证码完成授权",
	}, nil
}

// DeviceTokenPoller is the poll_device_token seam.
type DeviceTokenPoller interface {
	PollDeviceToken(deviceCode, verifier, site, proxy string) (map[string]any, *RefreshError)
}

// LoginPollResult is the poll outcome.
type LoginPollResult struct {
	State     string
	AccountID string
	Message   string
}

// IdentityFetcher fills the account's real upstream id.
type IdentityFetcher func(account *AccountRecord) (realUserID, label string)

// LoginPoll redeems one device-code attempt: pending/slow_down is the
// expected answer while the human types; anything else is a failure.
// On success the account is written with the upstream id as its key
// (the file name is the ledger's account id, so it must be stable —
// never the label).
func LoginPoll(poller DeviceTokenPoller, identity IdentityFetcher, directory string, handle LoginHandle) (*LoginPollResult, error) {
	payload, upErr := poller.PollDeviceToken(handle.DeviceCode, handle.Verifier, handle.Site, handle.Proxy)
	if upErr != nil {
		if upErr.Code == "authorization_pending" || upErr.Code == "slow_down" {
			return &LoginPollResult{State: "pending", Message: "等待你在浏览器完成授权"}, nil
		}
		return &LoginPollResult{State: "failed", Message: upErr.Message}, nil
	}
	account := AccountRecord{
		Site:     handle.Site,
		Region:   handle.Site,
		EgressID: handle.EgressID,
		Proxy:    handle.Proxy,
		Enabled:  true,
	}
	applyToRecord(&account, payload)
	realID := ""
	label := ""
	if identity != nil {
		realID, label = identity(&account)
	}
	if realID != "" {
		account.UID = fmt.Sprintf("mcode-%s-%s", handle.Site, realID)
	} else {
		account.UID = fmt.Sprintf("mcode-%s-%d", handle.Site, time.Now().Unix())
	}
	if label == "" {
		label = account.UID
	}
	account.Label = label
	account.RealUserID = realID
	path, err := SaveRecord(&account, directory)
	if err != nil {
		return nil, err
	}
	return &LoginPollResult{
		State:     "done",
		AccountID: account.UID,
		Message:   "授权成功，账号已加入池（" + path + "）",
	}, nil
}
