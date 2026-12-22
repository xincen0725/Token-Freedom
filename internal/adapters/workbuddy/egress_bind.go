// Package workbuddy — P8 egress-slot slice: binding one account to an exit
// slot and resolving the exit its requests must leave through (legacy
// providers/workbuddy_native.py lines 2593-2626 and 3389-3422).
package workbuddy

import (
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/egress"
)

// EgressError is a refused exit declaration. The codes mirror the legacy
// UpstreamError codes the console sees.
type EgressError struct {
	Code    string
	Message string
}

func (e *EgressError) Error() string { return e.Message }

// EgressCatalog is the read-only view of the exit pool the binding needs:
// whether a slot exists and whether it is enabled. *egress.Pool satisfies
// it, and tests can supply a small fake.
type EgressCatalog interface {
	Get(egressID string) (egress.EgressSpec, bool)
}

// EgressBinding is the outcome of binding or unbinding one account.
type EgressBinding struct {
	OK        bool
	AccountID string
	EgressID  string
	Message   string
}

// BindAccountEgress ports set_account_egress.
//
// Refuses a slot that the pool does not know: the binding is applied on the
// next request, and a typo would surface there as a per-request failure
// instead of a console error the operator can see. "direct" and the empty
// string both mean "unbind" — there is no slot named direct, that word is
// the absence of one.
//
// accountsDir is the directory whose sibling state.json holds the binding;
// catalog nil means no pool is configured and any non-empty slot is
// refused (the pool cannot know it).
func BindAccountEgress(accountsDir string, catalog EgressCatalog, accountID, egressID string) (EgressBinding, error) {
	slot := strings.TrimSpace(egressID)
	if slot != "" && strings.EqualFold(slot, "direct") {
		slot = ""
	}
	if slot != "" {
		if catalog == nil {
			return EgressBinding{}, &EgressError{
				Code:    "egress_slot_unknown",
				Message: "出口槽 " + quoteSlot(slot) + " 不存在（config.toml 与运行时槽位里都没有）",
			}
		}
		spec, ok := catalog.Get(slot)
		if !ok {
			return EgressBinding{}, &EgressError{
				Code:    "egress_slot_unknown",
				Message: "出口槽 " + quoteSlot(slot) + " 不存在（config.toml 与运行时槽位里都没有）",
			}
		}
		if !spec.Enabled {
			return EgressBinding{}, &EgressError{
				Code:    "egress_slot_disabled",
				Message: "出口槽 " + quoteSlot(slot) + " 已停用",
			}
		}
	}
	cleaned, err := SetEgress(accountsDir, accountID, slot)
	if err != nil {
		return EgressBinding{}, err
	}
	message := "已改为直连"
	if cleaned != "" {
		message = "已绑定出口槽 " + cleaned
	}
	return EgressBinding{OK: true, AccountID: accountID, EgressID: cleaned, Message: message}, nil
}

// quoteSlot renders a slot with the legacy repr spelling ('slot').
func quoteSlot(slot string) string {
	return "'" + slot + "'"
}

// ResolvedEgress is the exit an account's request must leave through.
type ResolvedEgress struct {
	Spec egress.EgressSpec
	// Direct is true when no slot or inline proxy was declared — the normal
	// state for an account that declares nothing.
	Direct bool
}

// ResolveAccountEgress ports _client_for's choice of exit: with an egress
// pool the account's own slot (or inline proxy) decides the exit; without
// one the request goes direct, which is the normal state for an account
// that declares nothing. A slot that cannot be honoured is an error, never
// a silent fallback to direct — a fallback would put two supposedly
// isolated accounts on the same IP.
//
// pool nil means no pool is configured: the account's declaration cannot be
// honoured, so a non-empty slot is still an error while inline proxy and
// "nothing declared" are direct.
func ResolveAccountEgress(pool *egress.Pool, egressID, proxy string) (ResolvedEgress, error) {
	slot := strings.TrimSpace(egressID)
	inline := strings.TrimSpace(proxy)
	if pool == nil {
		if slot != "" && slot != egress.DIRECT {
			return ResolvedEgress{}, &EgressError{
				Code:    "egress_unavailable",
				Message: "workbuddy account: 出口不可用：出口池未配置",
			}
		}
		if inline != "" {
			spec, err := egress.NewSpec("inline", inline, "")
			if err != nil {
				return ResolvedEgress{}, &EgressError{Code: "egress_unavailable", Message: err.Error()}
			}
			return ResolvedEgress{Spec: spec}, nil
		}
		return ResolvedEgress{Spec: egress.DirectSpec(), Direct: true}, nil
	}
	spec, err := pool.Resolve(slot, inline)
	if err != nil {
		return ResolvedEgress{}, &EgressError{
			Code:    "egress_unavailable",
			Message: "workbuddy account: 出口不可用：" + err.Error(),
		}
	}
	return ResolvedEgress{Spec: spec, Direct: spec.IsDirect()}, nil
}
