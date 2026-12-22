// Package workbuddy — P8 panel slice: the console's limits board and the
// account rows (legacy providers/workbuddy_native.py panel_snapshot lines
// 3698-3803). Pure data: the caller renders it.
package workbuddy

import (
	"sort"
	"strconv"
	"strings"
)

// PanelLimitRow is one line of the limits board: either a model's own
// daily window (kind "daily") or the account-wide parking a transient 429
// earned (kind "rate").
type PanelLimitRow struct {
	AccountID string
	Label     string
	Model     string
	Kind      string
	Until     int64
	Certain   bool
	Detail    string
}

// PanelAccountRow is one account card.
type PanelAccountRow struct {
	AccountID              string
	Label                  string
	Enabled                bool
	Status                 string
	Detail                 string
	EgressID               string
	ReserveCredits         float64
	ReserveCreditsOverride *float64
}

// PanelLabel is the display name of one account: the operator's rename
// first, then the email, the nickname, and finally the uid prefix.
//
// The rename lives in the gateway state, not in the sidecar-owned
// credential file; showing the email here meant a rename vanished from the
// panel (measured 2026-12-19: workbuddy rows could not be renamed at all).
func PanelLabel(account AccountFields) string {
	if strings.TrimSpace(account.Label) != "" {
		return account.Label
	}
	if strings.TrimSpace(account.Email) != "" {
		return account.Email
	}
	if strings.TrimSpace(account.Nickname) != "" {
		return account.Nickname
	}
	uid := account.UID
	if len(uid) > 12 {
		uid = uid[:12]
	}
	return uid
}

// PanelLimits builds the limits board, sorted by (until, label, model).
func PanelLimits(accounts []AccountFields, now int64) []PanelLimitRow {
	rows := []PanelLimitRow{}
	for _, account := range accounts {
		label := PanelLabel(account)
		for modelName, entry := range account.ModelQuota {
			until, _ := jsonNumber(entry["reset_at"])
			percent, _ := jsonNumber(entry["percent"])
			// An entry that is not at 100 percent, or whose reset instant has
			// already passed, is not a limit the operator needs to see.
			if percent < 100 || until <= float64(now) {
				continue
			}
			rows = append(rows, PanelLimitRow{
				AccountID: account.UID,
				Label:     label,
				Model:     modelName,
				// "daily" is the model's own window; "rate" is the account-wide
				// parking that a transient 429 earns.
				Kind:  "daily",
				Until: int64(until),
				// A time the upstream stated is a fact; the local midnight
				// fallback is only an estimate, and the panel says so instead
				// of pretending they are the same.
				Certain: entry["reset_source"] == "upstream",
				Detail:  account.LastError,
			})
		}
		if account.CooldownUntil > float64(now) {
			rows = append(rows, PanelLimitRow{
				AccountID: account.UID,
				Label:     label,
				Model:     "",
				Kind:      "rate",
				Until:     int64(account.CooldownUntil),
				Certain:   true,
				Detail:    account.LastError,
			})
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Until != rows[j].Until {
			return rows[i].Until < rows[j].Until
		}
		if rows[i].Label != rows[j].Label {
			return rows[i].Label < rows[j].Label
		}
		return rows[i].Model < rows[j].Model
	})
	return rows
}

// PanelStatus is the status column: a disabled_reason makes the account
// "cooling", an expired credential "expired", a disabled account
// "disabled", a guard-parked one "parked", and everything else "ready".
//
// A guard that parks an account has to say so here: the whole complaint
// about a limit that "does nothing" is that the card looks identical
// whether it fired or not. Reported against a *paid* model, because that is
// the only case where the credit floor applies — free models keep flowing
// regardless.
func PanelStatus(account AccountFields, now float64, tokenLimit, creditLimit int, guard func(AccountFace) string) string {
	if account.DisabledReason != "" {
		return "cooling"
	}
	if account.ExpiresAt != 0 && account.ExpiresAt <= now {
		return "expired"
	}
	if !account.Enabled {
		return "disabled"
	}
	if guard != nil {
		face := AccountFace{
			UID:            account.UID,
			ReserveCredits: 0,
		}
		if account.ReserveCreditsOverride != nil {
			face.ReserveCredits = *account.ReserveCreditsOverride
		}
		if reason := guard(face); reason != "" {
			return "parked"
		}
	}
	return "ready"
}

// PanelRows builds the account cards.
func PanelRows(accounts []AccountFields, now float64, tokenLimit, creditLimit int) []PanelAccountRow {
	rows := []PanelAccountRow{}
	for _, account := range accounts {
		status := "ready"
		parts := []string{}
		if account.ExpiresAt != 0 {
			left := int(account.ExpiresAt-now) / 86400
			if left < 0 {
				left = 0
			}
			parts = append(parts, "left:"+strconv.Itoa(left)+"d")
		}
		switch {
		case account.DisabledReason != "":
			status = "cooling"
			parts = append(parts, account.DisabledReason)
		case account.ExpiresAt != 0 && account.ExpiresAt <= now:
			status = "expired"
		case !account.Enabled:
			status = "disabled"
		}
		egressID := account.EgressID
		if account.Proxy != "" && account.EgressID == "" {
			egressID = "inline"
		}
		rows = append(rows, PanelAccountRow{
			AccountID:              account.UID,
			Label:                  PanelLabel(account),
			Enabled:                account.Enabled,
			Status:                 status,
			Detail:                 strings.Join(parts, " "),
			EgressID:               egressID,
			ReserveCreditsOverride: account.ReserveCreditsOverride,
		})
	}
	return rows
}
