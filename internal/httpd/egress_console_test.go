package httpd

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/service"
)

// newEgressConsoleServer builds a server whose egress pool reads one
// config-origin slot ("cfg") from the providers file and persists runtime
// slots under <state_dir>/egress_slots.json.
func newEgressConsoleServer(t *testing.T) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	providersFile := filepath.Join(dir, "providers.toml")
	config := "[[egress]]\nid = \"cfg\"\nproxy = \"socks5://127.0.0.1:1080\"\nlabel = \"Config Exit\"\n"
	if err := os.WriteFile(providersFile, []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(dir, "state")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	srv, _ := newSettingsServer(t)
	srv.Config.ProvidersFile = providersFile
	srv.Registry = service.NewRegistry(nil, nil, stateDir)
	return srv, stateDir
}

func egressIDs(t *testing.T, payload map[string]any) []string {
	t.Helper()
	rows, ok := payload["egress"].([]any)
	if !ok {
		t.Fatalf("egress is not an array: %#v", payload["egress"])
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.(map[string]any)["id"].(string))
	}
	return ids
}

func persistedSlots(t *testing.T, stateDir string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(stateDir, "egress_slots.json"))
	if err != nil {
		t.Fatalf("read slot store: %v", err)
	}
	var doc struct {
		Slots []map[string]any `json:"slots"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("slot store is not JSON: %v (%s)", err, raw)
	}
	if doc.Slots == nil {
		t.Fatalf("slot store slots missing or null: %s", raw)
	}
	return doc.Slots
}

// TestConsoleEgressSlotSaveCreatesRuntimeSlotAndPersists: a fresh slot with a
// subscription is saved as a runtime slot, its dialable inline nodes are
// expanded immediately into "<id>#n" children (skipped nodes reported), the
// pool table carries direct → config → runtime → child, and the store holds
// the runtime rows only.
func TestConsoleEgressSlotSaveCreatesRuntimeSlotAndPersists(t *testing.T) {
	srv, stateDir := newEgressConsoleServer(t)
	rec := do(t, srv, "POST", "/api/console/egress/slots", `{"id":"  air  ","subscription":"socks5://10.0.0.3:1080#n1\n ss://YWVzLTEyOC1nY206cGFzcw==@9.9.9.9:443#skipme \n\n"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	payload := decodeObject(t, rec)
	if payload["ok"] != true || payload["converter"] != "" || payload["converter_slot"] != "" || payload["parked"] != false {
		t.Fatalf("envelope = %#v", payload)
	}
	slot := payload["slot"].(map[string]any)
	if slot["id"] != "air" || slot["label"] != "" || slot["enabled"] != true || slot["origin"] != "runtime" || slot["proxy"] != "" || slot["parent"] != "" {
		t.Fatalf("slot = %#v", slot)
	}
	if sub := slot["subscription"].([]any); len(sub) != 2 || sub[0] != "socks5://10.0.0.3:1080#n1" || sub[1] != "ss://YWVzLTEyOC1nY206cGFzcw==@9.9.9.9:443#skipme" {
		t.Fatalf("subscription = %#v", sub)
	}
	expanded := payload["expanded"].(map[string]any)
	section := expanded["air"].(map[string]any)
	if slots := section["slots"].([]any); len(slots) != 1 || slots[0] != "air#1" {
		t.Fatalf("expanded slots = %#v", slots)
	}
	if skipped := section["skipped"].([]any); len(skipped) != 1 || skipped[0] != "skipme" {
		t.Fatalf("expanded skipped = %#v", skipped)
	}
	if errs := section["errors"].([]any); len(errs) != 0 {
		t.Fatalf("expanded errors = %#v", errs)
	}
	if ids := egressIDs(t, payload); !reflect.DeepEqual(ids, []string{"direct", "cfg", "air", "air#1"}) {
		t.Fatalf("pool ids = %v", ids)
	}
	rows := persistedSlots(t, stateDir)
	if len(rows) != 2 || rows[0]["id"] != "air" || rows[1]["id"] != "air#1" {
		t.Fatalf("persisted rows = %#v", rows)
	}
	if rows[0]["enabled"] != true || rows[0]["label"] != "" || rows[0]["proxy"] != "" {
		t.Fatalf("persisted parent = %#v", rows[0])
	}
	if sub := rows[0]["subscription"].([]any); len(sub) != 2 {
		t.Fatalf("persisted subscription = %#v", rows[0]["subscription"])
	}
	child := rows[1]
	if child["proxy"] != "socks5://10.0.0.3:1080" || child["label"] != "n1" || child["enabled"] != true || child["local_address"] != "" {
		t.Fatalf("persisted child = %#v", child)
	}
	if _, hasParent := child["parent"]; hasParent {
		t.Fatalf("legacy slot store does not persist parent: %#v", child)
	}
}

// TestConsoleEgressSlotSavePartialUpdatesKeepUnsentFields: rename, an enabled
// flip or an inline edit that does not carry the proxy keeps the stored
// address (keep_proxy), label/local_address/parent/enabled absent from the
// payload keep their existing values, present keys (even empty) win, a fresh
// subscription expands immediately, an unchanged one on an enabled slot
// expands again after a pool reload without duplicating the child's order
// entry, and config-origin/invalid slots are refused with the legacy answers.
func TestConsoleEgressSlotSavePartialUpdatesKeepUnsentFields(t *testing.T) {
	srv, stateDir := newEgressConsoleServer(t)
	rec := do(t, srv, "POST", "/api/console/egress/slots", `{"id":"px","proxy":"http://user:secret@127.0.0.1:3128","label":"First"}`)
	if rec.Code != 200 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	payload := decodeObject(t, rec)
	proxyShown := payload["slot"].(map[string]any)["proxy"].(string)
	if payload["slot"].(map[string]any)["label"] != "First" || strings.Contains(proxyShown, "secret") || !strings.Contains(proxyShown, "127.0.0.1:3128") {
		t.Fatalf("created slot = %#v", payload["slot"])
	}
	if expanded := payload["expanded"].(map[string]any); len(expanded) != 0 {
		t.Fatalf("plain slot expanded = %#v", expanded)
	}
	if rows := persistedSlots(t, stateDir); len(rows) != 1 || rows[0]["proxy"] != "http://user:secret@127.0.0.1:3128" {
		t.Fatalf("store must keep the real proxy: %#v", rows)
	}

	rec = do(t, srv, "POST", "/api/console/egress/slots", `{"id":"px","keep_proxy":true,"label":"Renamed"}`)
	if rec.Code != 200 {
		t.Fatalf("rename: %d %s", rec.Code, rec.Body.String())
	}
	slot := decodeObject(t, rec)["slot"].(map[string]any)
	if slot["label"] != "Renamed" || slot["proxy"] != proxyShown || slot["enabled"] != true || slot["local_address"] != "" {
		t.Fatalf("after rename = %#v", slot)
	}
	rec = do(t, srv, "POST", "/api/console/egress/slots", `{"id":"px","keep_proxy":true,"enabled":false}`)
	slot = decodeObject(t, rec)["slot"].(map[string]any)
	if slot["enabled"] != false || slot["proxy"] != proxyShown || slot["label"] != "Renamed" {
		t.Fatalf("after parking = %#v", slot)
	}

	// A full save may carry a fresh subscription: it expands at once.
	rec = do(t, srv, "POST", "/api/console/egress/slots", `{"id":"px","enabled":true,"proxy":"http://127.0.0.1:3129","local_address":"","parent":"p1","label":"L2","subscription":["socks5://10.0.0.8:1080#n8"]}`)
	if rec.Code != 200 {
		t.Fatalf("full save: %d %s", rec.Code, rec.Body.String())
	}
	payload = decodeObject(t, rec)
	slot = payload["slot"].(map[string]any)
	if slot["proxy"] != "http://127.0.0.1:3129" || slot["label"] != "L2" || slot["parent"] != "p1" || slot["enabled"] != true {
		t.Fatalf("after full save = %#v", slot)
	}
	if section := payload["expanded"].(map[string]any)["px"].(map[string]any); len(section["slots"].([]any)) != 1 || section["slots"].([]any)[0] != "px#1" {
		t.Fatalf("fresh subscription expansion = %#v", payload["expanded"])
	}
	if ids := egressIDs(t, payload); !reflect.DeepEqual(ids, []string{"direct", "cfg", "px", "px#1"}) {
		t.Fatalf("ids after full save = %v", ids)
	}
	// The pool lives for the process lifetime, so the child stays registered
	// with its Parent. The next partial save inherits the recorded
	// subscription lines; because the container is enabled it re-expands: the
	// previous child is replaced in place with a single order entry.
	rec = do(t, srv, "POST", "/api/console/egress/slots", `{"id":"px","label":"NoProxy"}`)
	if rec.Code != 200 {
		t.Fatalf("partial without proxy: %d %s", rec.Code, rec.Body.String())
	}
	payload = decodeObject(t, rec)
	slot = payload["slot"].(map[string]any)
	if slot["proxy"] != "" || slot["label"] != "NoProxy" || slot["parent"] != "p1" || len(slot["subscription"].([]any)) != 1 {
		t.Fatalf("absent proxy clears it, absent subscription keeps lines: %#v", slot)
	}
	section := payload["expanded"].(map[string]any)["px"].(map[string]any)
	if len(section["slots"].([]any)) != 1 || section["slots"].([]any)[0] != "px#1" || len(section["errors"].([]any)) != 0 {
		t.Fatalf("re-expansion after reload = %#v", section)
	}
	if ids := egressIDs(t, payload); !reflect.DeepEqual(ids, []string{"direct", "cfg", "px", "px#1"}) {
		t.Fatalf("re-expanded ids = %v (child must keep one position)", ids)
	}

	// Refusals keep the legacy detail texts.
	if rec := do(t, srv, "POST", "/api/console/egress/slots", `{"id":" ","proxy":"http://x"}`); rec.Code != 400 || detailOf(t, rec) != "id 不能为空" {
		t.Fatalf("blank id: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(t, srv, "POST", "/api/console/egress/slots", `{"id":"badproxy","proxy":"ftp://1.2.3.4:21"}`); rec.Code != 400 || !strings.Contains(detailOf(t, rec), "unsupported proxy scheme") {
		t.Fatalf("bad scheme: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(t, srv, "POST", "/api/console/egress/slots", `{"id":"both","proxy":"http://127.0.0.1:1","local_address":"127.0.0.1"}`); rec.Code != 400 || !strings.Contains(detailOf(t, rec), "mutually exclusive") {
		t.Fatalf("proxy+local: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(t, srv, "POST", "/api/console/egress/slots", `not json`); rec.Code != 400 || detailOf(t, rec) != "请求体必须是 JSON" {
		t.Fatalf("bad body: %d %s", rec.Code, rec.Body.String())
	}
	// Editing a config.toml slot is an uncaught legacy EgressError → generic
	// 500 internal_error envelope.
	rec = do(t, srv, "POST", "/api/console/egress/slots", `{"id":"cfg","proxy":"http://127.0.0.1:3128"}`)
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), `"code":"internal_error"`) || !strings.Contains(rec.Body.String(), `"message":"internal server error"`) {
		t.Fatalf("config slot edit: %d %s", rec.Code, rec.Body.String())
	}
	// The store never contains the config slot or the refused ids.
	for _, row := range persistedSlots(t, stateDir) {
		id := row["id"].(string)
		if id == "cfg" || id == "badproxy" || id == "both" {
			t.Fatalf("unexpected persisted row %s", id)
		}
	}
	if code := nonLoopback(t, srv, "POST", "/api/console/egress/slots", `{"id":"x","proxy":"http://127.0.0.1:3128"}`); code != 403 {
		t.Fatalf("non-loopback save = %d", code)
	}
}

// TestConsoleEgressSlotSaveEnableFlipControlsExpansion: a fresh subscription
// expands even when created disabled; a plain 停用 (no subscription lines in
// the payload) keeps the recorded links without re-expanding; re-enabling
// expands again; any other save of an enabled container re-expands; an
// explicit empty subscription clears the lines and expands nothing.
func TestConsoleEgressSlotSaveEnableFlipControlsExpansion(t *testing.T) {
	srv, stateDir := newEgressConsoleServer(t)
	rec := do(t, srv, "POST", "/api/console/egress/slots", `{"id":"parked","proxy":"","enabled":false,"subscription":"socks5://10.0.0.4:1080#pnode"}`)
	if rec.Code != 200 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	payload := decodeObject(t, rec)
	if payload["slot"].(map[string]any)["enabled"] != false {
		t.Fatalf("created enabled = %#v", payload["slot"])
	}
	if section, ok := payload["expanded"].(map[string]any)["parked"]; !ok || len(section.(map[string]any)["slots"].([]any)) != 1 {
		t.Fatalf("a fresh subscription expands even when parked: %#v", payload["expanded"])
	}
	if ids := egressIDs(t, payload); !reflect.DeepEqual(ids, []string{"direct", "cfg", "parked", "parked#1"}) {
		t.Fatalf("ids after create = %v", ids)
	}

	// Plain 停用: links inherited, nothing re-expanded, child untouched.
	rec = do(t, srv, "POST", "/api/console/egress/slots", `{"id":"parked","keep_proxy":true,"enabled":false}`)
	payload = decodeObject(t, rec)
	if expanded := payload["expanded"].(map[string]any); len(expanded) != 0 {
		t.Fatalf("a plain park must not re-expand: %#v", expanded)
	}
	if slot := payload["slot"].(map[string]any); len(slot["subscription"].([]any)) != 1 || slot["enabled"] != false {
		t.Fatalf("links must survive a park: %#v", slot)
	}
	if ids := egressIDs(t, payload); !reflect.DeepEqual(ids, []string{"direct", "cfg", "parked", "parked#1"}) {
		t.Fatalf("ids after park = %v", ids)
	}
	// Re-enable: expands again.
	rec = do(t, srv, "POST", "/api/console/egress/slots", `{"id":"parked","keep_proxy":true,"enabled":true}`)
	payload = decodeObject(t, rec)
	if section, ok := payload["expanded"].(map[string]any)["parked"]; !ok || section.(map[string]any)["slots"].([]any)[0] != "parked#1" {
		t.Fatalf("re-enable expansion = %#v", payload["expanded"])
	}
	if ids := egressIDs(t, payload); !reflect.DeepEqual(ids, []string{"direct", "cfg", "parked", "parked#1"}) {
		t.Fatalf("ids after re-enable = %v", ids)
	}
	// Rename while enabled still re-expands (every other save does).
	rec = do(t, srv, "POST", "/api/console/egress/slots", `{"id":"parked","label":"Parked Node","keep_proxy":true}`)
	payload = decodeObject(t, rec)
	slot := payload["slot"].(map[string]any)
	if slot["label"] != "Parked Node" || slot["enabled"] != true || len(slot["subscription"].([]any)) != 1 {
		t.Fatalf("rename slot = %#v", slot)
	}
	if _, ok := payload["expanded"].(map[string]any)["parked"]; !ok {
		t.Fatalf("rename of an enabled container re-expands: %#v", payload["expanded"])
	}
	// An explicit empty subscription clears the recorded lines and expands
	// nothing.
	rec = do(t, srv, "POST", "/api/console/egress/slots", `{"id":"parked","keep_proxy":true,"subscription":""}`)
	payload = decodeObject(t, rec)
	slot = payload["slot"].(map[string]any)
	if sub, ok := slot["subscription"].([]any); !ok || len(sub) != 0 {
		t.Fatalf("cleared subscription = %#v", slot["subscription"])
	}
	if expanded := payload["expanded"].(map[string]any); len(expanded) != 0 {
		t.Fatalf("cleared subscription must not expand: %#v", expanded)
	}
	rows := persistedSlots(t, stateDir)
	for _, row := range rows {
		if row["id"] == "parked" {
			if sub, ok := row["subscription"].([]any); !ok || len(sub) != 0 {
				t.Fatalf("persisted cleared subscription = %#v", row["subscription"])
			}
		}
	}
}

// TestConsoleEgressSlotDeleteRemovesSlotChildrenAndStore: deleting a runtime
// slot drops it (and a container's children) from the pool and the store;
// unknown ids are 404 and config.toml slots are refused 400 with the legacy
// single-quoted wording; the routes are loopback-only and a missing pool is
// the legacy 503.
func TestConsoleEgressSlotDeleteRemovesSlotChildrenAndStore(t *testing.T) {
	srv, stateDir := newEgressConsoleServer(t)
	rec := do(t, srv, "POST", "/api/console/egress/slots", `{"id":"del","proxy":"http://127.0.0.1:3128","label":"D"}`)
	if rec.Code != 200 {
		t.Fatalf("create del: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, srv, "POST", "/api/console/egress/slots", `{"id":"cont","subscription":"http://u:p@1.2.3.4:8080#a\nsocks5://10.0.0.5:1080#b"}`)
	if rec.Code != 200 {
		t.Fatalf("create cont: %d %s", rec.Code, rec.Body.String())
	}
	if ids := egressIDs(t, decodeObject(t, rec)); !reflect.DeepEqual(ids, []string{"direct", "cfg", "del", "cont", "cont#1", "cont#2"}) {
		t.Fatalf("ids before delete = %v", ids)
	}

	rec = do(t, srv, "DELETE", "/api/console/egress/slots/del", "")
	if rec.Code != 200 {
		t.Fatalf("delete del: %d %s", rec.Code, rec.Body.String())
	}
	payload := decodeObject(t, rec)
	if payload["ok"] != true {
		t.Fatalf("delete response = %#v", payload)
	}
	if ids := egressIDs(t, payload); !reflect.DeepEqual(ids, []string{"direct", "cfg", "cont", "cont#1", "cont#2"}) {
		t.Fatalf("ids after delete = %v", ids)
	}
	rows := persistedSlots(t, stateDir)
	if len(rows) != 3 || rows[0]["id"] != "cont" || rows[1]["id"] != "cont#1" || rows[2]["id"] != "cont#2" {
		t.Fatalf("store after delete = %#v", rows)
	}

	rec = do(t, srv, "DELETE", "/api/console/egress/slots/nope", "")
	if rec.Code != 404 || detailOf(t, rec) != "出口槽 'nope' 不存在" {
		t.Fatalf("unknown delete: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, srv, "DELETE", "/api/console/egress/slots/cfg", "")
	if rec.Code != 400 || detailOf(t, rec) != "出口槽 'cfg' 来自 config.toml，不能在控制台删除" {
		t.Fatalf("config delete: %d %s", rec.Code, rec.Body.String())
	}
	// The refused deletes left the store untouched (cont still deletable
	// below proves the pool still held it).
	if rows := persistedSlots(t, stateDir); len(rows) != 3 {
		t.Fatalf("refused deletes touched the store: %#v", rows)
	}

	// Deleting the container removes its children too and leaves an empty
	// (non-null) runtime list on disk.
	rec = do(t, srv, "DELETE", "/api/console/egress/slots/cont", "")
	if rec.Code != 200 {
		t.Fatalf("delete cont: %d %s", rec.Code, rec.Body.String())
	}
	payload = decodeObject(t, rec)
	if ids := egressIDs(t, payload); !reflect.DeepEqual(ids, []string{"direct", "cfg"}) {
		t.Fatalf("ids after container delete = %v", ids)
	}
	if rows := persistedSlots(t, stateDir); len(rows) != 0 {
		t.Fatalf("store after container delete = %#v", rows)
	}

	if code := nonLoopback(t, srv, "DELETE", "/api/console/egress/slots/del", ""); code != 403 {
		t.Fatalf("non-loopback delete = %d", code)
	}
	if code := nonLoopback(t, srv, "POST", "/api/console/egress/slots", `{"id":"x"}`); code != 403 {
		t.Fatalf("non-loopback save = %d", code)
	}
	// No live registry → the pool is not initialised (legacy 503 detail).
	bare, _ := newSettingsServer(t)
	if rec := do(t, bare, "POST", "/api/console/egress/slots", `{"id":"x","proxy":"http://127.0.0.1:3128"}`); rec.Code != 503 || detailOf(t, rec) != "出口池未初始化" {
		t.Fatalf("missing pool save: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(t, bare, "DELETE", "/api/console/egress/slots/x", ""); rec.Code != 503 || detailOf(t, rec) != "出口池未初始化" {
		t.Fatalf("missing pool delete: %d %s", rec.Code, rec.Body.String())
	}
}
