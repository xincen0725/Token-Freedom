// Package workbuddy — P8 panel tests. The two limits-board cases port
// test_workbuddy_stability.py lines 691-723; the account-row and ordering
// cases cover panel_snapshot lines 3749-3803.
package workbuddy_test

import (
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
)

func panelAccount(uid string) workbuddy.AccountFields {
	return workbuddy.AccountFields{
		UID: uid, Domain: "www.workbuddy.ai", Realm: "intl",
		AccessToken: "tok", Enabled: true,
		ModelQuota: map[string]map[string]any{},
	}
}

// The panel shows the model, the kind and the recovery time, and marks a
// stated instant as certain.
func TestThePanelShowsModelTypeAndRecoveryTime(t *testing.T) {
	account := panelAccount("a")
	now := int64(time.Now().Unix())
	reset := float64(now + 3600)
	account.ModelQuota["glm-5.3"] = map[string]any{
		"percent": 100.0, "reset_at": reset, "reset_source": "upstream",
	}
	rows := workbuddy.PanelLimits([]workbuddy.AccountFields{account}, now)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	row := rows[0]
	if row.Model != "glm-5.3" || row.Kind != "daily" || !row.Certain || row.Until != int64(reset) {
		t.Fatalf("row = %+v", row)
	}
	if row.AccountID != "a" {
		t.Fatalf("account id = %q", row.AccountID)
	}
}

// A transient park and a daily cap are separate rows.
func TestThePanelSeparatesATransientParkFromADailyCap(t *testing.T) {
	account := panelAccount("a")
	now := int64(time.Now().Unix())
	account.CooldownUntil = float64(now + 90)
	account.ModelQuota["glm-5.3"] = map[string]any{
		"percent": 100.0, "reset_at": float64(now + 3600), "reset_source": "upstream",
	}
	rows := workbuddy.PanelLimits([]workbuddy.AccountFields{account}, now)
	kinds := []string{}
	for _, row := range rows {
		kinds = append(kinds, row.Kind)
	}
	if len(kinds) != 2 || kinds[0] != "rate" || kinds[1] != "daily" {
		t.Fatalf("kinds = %v, want [rate daily] (sorted by until)", kinds)
	}
	// The rate row has no model and is always certain.
	if rows[0].Model != "" || !rows[0].Certain {
		t.Fatalf("rate row = %+v", rows[0])
	}
}

// A sub-100 percent entry or an expired one is not shown; an estimated
// reset is shown but not marked certain.
func TestTheLimitsBoardSkipsNonWallsAndMarksEstimates(t *testing.T) {
	account := panelAccount("a")
	now := int64(time.Now().Unix())
	account.ModelQuota["below"] = map[string]any{"percent": 87.0, "reset_at": float64(now + 600)}
	account.ModelQuota["expired"] = map[string]any{"percent": 100.0, "reset_at": float64(now - 10)}
	account.ModelQuota["estimated"] = map[string]any{
		"percent": 100.0, "reset_at": float64(now + 600), "reset_source": "estimated",
	}
	rows := workbuddy.PanelLimits([]workbuddy.AccountFields{account}, now)
	if len(rows) != 1 || rows[0].Model != "estimated" {
		t.Fatalf("rows = %+v", rows)
	}
	if rows[0].Certain {
		t.Fatal("an estimated reset was marked certain")
	}
}

// The board is sorted by until, then label, then model.
func TestTheLimitsBoardIsSortedByUntilThenLabelThenModel(t *testing.T) {
	now := int64(time.Now().Unix())
	a := panelAccount("a")
	b := panelAccount("b")
	b.Label = "Beta"
	a.Label = "Alpha"
	a.ModelQuota["m2"] = map[string]any{"percent": 100.0, "reset_at": float64(now + 500)}
	a.ModelQuota["m1"] = map[string]any{"percent": 100.0, "reset_at": float64(now + 500)}
	b.ModelQuota["m1"] = map[string]any{"percent": 100.0, "reset_at": float64(now + 500)}
	a.ModelQuota["earliest"] = map[string]any{"percent": 100.0, "reset_at": float64(now + 100)}
	rows := workbuddy.PanelLimits([]workbuddy.AccountFields{a, b}, now)
	if rows[0].Model != "earliest" {
		t.Fatalf("first row = %+v", rows[0])
	}
	// Same until (now+500): Alpha before Beta, then model order m1 < m2.
	if rows[1].Label != "Alpha" || rows[1].Model != "m1" {
		t.Fatalf("row 1 = %+v", rows[1])
	}
	if rows[2].Label != "Alpha" || rows[2].Model != "m2" {
		t.Fatalf("row 2 = %+v", rows[2])
	}
	if rows[3].Label != "Beta" || rows[3].Model != "m1" {
		t.Fatalf("row 3 = %+v", rows[3])
	}
}

// The label prefers the rename, then email, nickname and the uid prefix.
func TestThePanelLabelOrderAndTruncation(t *testing.T) {
	account := workbuddy.AccountFields{UID: "0123456789abcdef", ModelQuota: map[string]map[string]any{}}
	if got := workbuddy.PanelLabel(account); got != "0123456789ab" {
		t.Fatalf("uid label = %q, want 12 chars", got)
	}
	account.Nickname = "Nick"
	if got := workbuddy.PanelLabel(account); got != "Nick" {
		t.Fatalf("nickname label = %q", got)
	}
	account.Email = "me@example.com"
	if got := workbuddy.PanelLabel(account); got != "me@example.com" {
		t.Fatalf("email label = %q", got)
	}
	account.Label = "Renamed"
	if got := workbuddy.PanelLabel(account); got != "Renamed" {
		t.Fatalf("rename label = %q", got)
	}
}

// The card row: expires-in-days detail, status precedence, and the inline
// egress spelling.
func TestThePanelRowsStatusAndDetail(t *testing.T) {
	now := 1_700_000_000.0
	account := panelAccount("a")
	account.Email = "me@example.com"
	account.ExpiresAt = now + 3*86400 + 10
	row := workbuddy.PanelRows([]workbuddy.AccountFields{account}, now, 0, 0)[0]
	if row.Status != "ready" || row.Detail != "left:3d" {
		t.Fatalf("row = %+v", row)
	}
	if row.Label != "me@example.com" {
		t.Fatalf("label = %q", row.Label)
	}
	// disabled_reason wins over every other status and appends to detail.
	banned := panelAccount("b")
	banned.DisabledReason = "banned: risk"
	banned.Enabled = false
	row = workbuddy.PanelRows([]workbuddy.AccountFields{banned}, now, 0, 0)[0]
	if row.Status != "cooling" || row.Detail != "banned: risk" {
		t.Fatalf("banned row = %+v", row)
	}
	// An expired credential reads "expired".
	expired := panelAccount("c")
	expired.ExpiresAt = now - 10
	row = workbuddy.PanelRows([]workbuddy.AccountFields{expired}, now, 0, 0)[0]
	if row.Status != "expired" || row.Detail != "left:0d" {
		t.Fatalf("expired row = %+v", row)
	}
	// A disabled account reads "disabled".
	disabled := panelAccount("d")
	disabled.Enabled = false
	row = workbuddy.PanelRows([]workbuddy.AccountFields{disabled}, now, 0, 0)[0]
	if row.Status != "disabled" {
		t.Fatalf("disabled row = %+v", row)
	}
	// An inline proxy is reported as "inline" when no slot is bound.
	inline := panelAccount("e")
	inline.Proxy = "http://127.0.0.1:1080"
	row = workbuddy.PanelRows([]workbuddy.AccountFields{inline}, now, 0, 0)[0]
	if row.EgressID != "inline" {
		t.Fatalf("egress = %q, want inline", row.EgressID)
	}
	// A bound slot wins over the inline spelling.
	inline.EgressID = "sg-01"
	row = workbuddy.PanelRows([]workbuddy.AccountFields{inline}, now, 0, 0)[0]
	if row.EgressID != "sg-01" {
		t.Fatalf("egress = %q, want the bound slot", row.EgressID)
	}
}

// A guard can park the account; the status says so instead of looking
// identical to "ready".
func TestAGuardParkIsVisibleOnTheCard(t *testing.T) {
	now := 1_700_000_000.0
	account := panelAccount("a")
	zero := 0.0
	account.ReserveCreditsOverride = &zero
	status := workbuddy.PanelStatus(account, now, 0, 0, func(face workbuddy.AccountFace) string {
		if face.ReserveCredits == 0 {
			return "余额 0 ≤ 保留积分 0"
		}
		return ""
	})
	if status != "parked" {
		t.Fatalf("status = %q, want parked", status)
	}
	// No guard reason means ready.
	if got := workbuddy.PanelStatus(account, now, 0, 0, nil); got != "ready" {
		t.Fatalf("status = %q, want ready", got)
	}
}

// The override is carried verbatim so the console can show inherit vs
// explicit zero vs own floor.
func TestThePanelCarriesTheReserveOverride(t *testing.T) {
	now := 1_700_000_000.0
	owned := 12.5
	account := panelAccount("a")
	account.ReserveCreditsOverride = &owned
	row := workbuddy.PanelRows([]workbuddy.AccountFields{account}, now, 0, 0)[0]
	if row.ReserveCreditsOverride == nil || *row.ReserveCreditsOverride != 12.5 {
		t.Fatalf("override = %v", row.ReserveCreditsOverride)
	}
}
