package memory

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

func loadStoreGolden(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "legacy_store_golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var golden map[string]any
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("golden decode: %v", err)
	}
	return golden
}

// normalizeAgainst round-trips value through JSON (so ints and maps compare
// like the golden's decoded shapes) and rewrites the fixture root / real OS
// home into the golden's placeholders.
func normalizeAgainst(t *testing.T, value any, replacements [][2]string) any {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	var walk func(any) any
	walk = func(v any) any {
		switch typed := v.(type) {
		case string:
			for _, pair := range replacements {
				if pair[0] != "" {
					typed = strings.ReplaceAll(typed, pair[0], pair[1])
				}
			}
			return typed
		case []any:
			for index, item := range typed {
				typed[index] = walk(item)
			}
			return typed
		case map[string]any:
			for key, item := range typed {
				typed[key] = walk(item)
			}
			return typed
		}
		return v
	}
	return walk(out)
}

func put(t *testing.T, path, text string, mtime *time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	if mtime != nil {
		if err := os.Chtimes(path, *mtime, *mtime); err != nil {
			t.Fatal(err)
		}
	}
}

const legacyEnvelope = "# User Memory Profile\n> Last updated: 2027-01-01T00:00:00.000Z\n> Version: 0\n\n## Memory Block\n\nenvelope memory\nsecond line\n\n---\n\n<!-- RAW_JSON_START\n{\n  \"uid\": \"u1\",\n  \"memoryBlock\": \"envelope memory\\nsecond line\",\n  \"updatedAt\": \"2027-01-01T00:00:00.000Z\"\n}\nRAW_JSON_END -->\n"

type storeFixture struct {
	root, home, home2, legacy, gateway, proj string
	at                                       time.Time
	reps                                     [][2]string
}

func newStoreFixture(t *testing.T) *storeFixture {
	t.Helper()
	root := t.TempDir()
	f := &storeFixture{
		root: root, home: filepath.Join(root, "home"), home2: filepath.Join(root, "home2"),
		legacy: filepath.Join(root, "legacy"), gateway: filepath.Join(root, "gateway"),
		proj: filepath.Join(root, "proj"), at: time.Now(),
	}
	for _, dir := range []string{f.home, f.home2, f.legacy, f.gateway, f.proj} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	homeDir, _ := os.UserHomeDir()
	f.reps = [][2]string{{root, "<ROOT>"}, {homeDir, "<HOME>"}}
	t.Setenv("APIHUB_CLIENT_HOME", f.home)
	t.Setenv("APIHUB_MEMORY_ROOT", f.legacy)
	t.Setenv("APIHUB_GATEWAY_ROOT", f.gateway)
	t.Cleanup(func() { timeNow = time.Now })
	return f
}

func ts(base time.Time, delta time.Duration) *time.Time {
	value := base.Add(delta)
	return &value
}

func (f *storeFixture) seedHomes(t *testing.T) {
	t.Helper()
	put(t, filepath.Join(f.home, ".workbuddy", "user-u1-personal", "MEMORY.md"), "u1 profile\n", ts(f.at, -10*time.Second))
	put(t, filepath.Join(f.home, ".workbuddy", "user-u2-personal", "MEMORY.md"), "u2 profile\n", ts(f.at, -1000*time.Second))
	put(t, filepath.Join(f.home, ".zcode", "AGENTS.md"), "zcode instructions\n", nil)
	put(t, filepath.Join(f.home, ".qoder", "AGENTS.md"), "qoder instructions\n", nil)
	put(t, filepath.Join(f.legacy, "u9_memory.md"), "# User Memory Profile old u9\n", ts(f.at, -500*time.Second))
	put(t, filepath.Join(f.legacy, "u8_memory.md"), "# User Memory Profile old u8\n", ts(f.at, -20*time.Second))
}

func targetValue(target *Target) any {
	if target == nil {
		return nil
	}
	return map[string]any{"path": target.Path, "storage": target.Storage, "platform": target.Platform}
}

// TestMemoryPathsAndTargetsMatchLegacy compares MemoryPaths.AsDict/Absolute
// and FindMemoryTarget against the real legacy memory.py goldens: resolved
// home preference (.workbuddy over .workbuddy-ai), per-uid profile, newest
// user-*-personal match, CLI store fallback (.workbuddy-ai/memory/<uid>_memory.md,
// storage "profile"), ZCode/Qoder AGENTS.md, and nil for unknown platforms or
// no match.
func TestMemoryPathsAndTargetsMatchLegacy(t *testing.T) {
	f := newStoreFixture(t)
	f.seedHomes(t)
	golden := loadStoreGolden(t)

	paths := map[string]any{}
	for _, platform := range []string{"workbuddy", "zcode", "qoder", "grok", ""} {
		key := platform
		if key == "" {
			key = "<empty>"
		}
		today := time.Date(2027, 1, 1, 12, 0, 0, 0, time.Local)
		resolved := MemoryPaths(platform, "", today)
		paths[key] = map[string]any{"as_dict": resolved.AsDict(), "absolute": resolved.Absolute(f.proj)}
	}
	got := normalizeAgainst(t, paths, f.reps)
	if want := golden["paths"]; !reflect.DeepEqual(got, want) {
		t.Errorf("paths differ:\n got: %#v\nwant: %#v", got, want)
	}

	targets := map[string]any{}
	record := func(label, platform, uid string) {
		targets[label] = targetValue(FindMemoryTarget(platform, uid))
	}
	record("wb_u1", "workbuddy", "u1")
	record("wb_u2", "workbuddy", "u2")
	record("wb_any", "workbuddy", "")
	record("wb_u3", "workbuddy", "u3")
	record("wb_u9", "workbuddy", "u9")
	record("zcode", "zcode", "")
	record("qoder", "qoder", "")
	record("grok", "grok", "")
	record("empty", "", "")
	// No client file under this home: the CLI store answers.
	t.Setenv("APIHUB_CLIENT_HOME", f.home2)
	record("home2_wb_any", "workbuddy", "")
	record("home2_wb_u9", "workbuddy", "u9")
	record("home2_zcode", "zcode", "")
	// No legacy store either: nothing matches.
	t.Setenv("APIHUB_MEMORY_ROOT", filepath.Join(f.root, "nolegacy"))
	record("home2_nolegacy_wb_any", "workbuddy", "")
	t.Setenv("APIHUB_CLIENT_HOME", f.home)
	t.Setenv("APIHUB_MEMORY_ROOT", f.legacy)
	if got := normalizeAgainst(t, targets, f.reps); !reflect.DeepEqual(got, golden["targets"]) {
		t.Errorf("targets differ:\n got: %#v\nwant: %#v", got, golden["targets"])
	}
	scoped := map[string]any{"wb_u9": targets["wb_u9"], "wb_u1": targets["wb_u1"]}
	if got := normalizeAgainst(t, scoped, f.reps); !reflect.DeepEqual(got, golden["targets_scoped"]) {
		t.Errorf("scoped targets differ: %#v", got)
	}
	if got := FindMemoryFile("u1", "workbuddy"); got != filepath.Join(f.home, ".workbuddy", "user-u1-personal", "MEMORY.md") {
		t.Errorf("FindMemoryFile = %q", got)
	}
	if got := FindMemoryFile("u1", "grok"); got != "" {
		t.Errorf("FindMemoryFile(grok) = %q", got)
	}
}

func TestIsOversizedAndArchiveMatchLegacy(t *testing.T) {
	f := newStoreFixture(t)
	golden := loadStoreGolden(t)

	sizes := filepath.Join(f.root, "sizes")
	put(t, filepath.Join(sizes, "big.md"), strings.Repeat("a", 20001), nil)
	put(t, filepath.Join(sizes, "equal.md"), strings.Repeat("a", 20000), nil)
	put(t, filepath.Join(sizes, "small.md"), "abc", nil)
	if err := os.MkdirAll(filepath.Join(sizes, "folder.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	gotOversized := map[string]any{
		"big": IsOversized(filepath.Join(sizes, "big.md")), "equal": IsOversized(filepath.Join(sizes, "equal.md")),
		"small": IsOversized(filepath.Join(sizes, "small.md")), "missing": IsOversized(filepath.Join(sizes, "nope.md")),
		"dir": IsOversized(filepath.Join(sizes, "folder.md")),
	}
	if !reflect.DeepEqual(normalizeAgainst(t, gotOversized, f.reps), golden["oversized"]) {
		t.Errorf("oversized = %#v", gotOversized)
	}

	arch := filepath.Join(f.root, "arch")
	memText := "# Profile\n" + strings.Repeat("x", 21000)
	put(t, filepath.Join(arch, "MEMORY.md"), memText, nil)
	put(t, filepath.Join(arch, "small.md"), "tiny", nil)
	fixed := time.Date(2027, 1, 1, 12, 0, 0, 0, time.Local)
	res1 := ArchiveOversized(filepath.Join(arch, "MEMORY.md"), fixed)
	resSmall := ArchiveOversized(filepath.Join(arch, "small.md"), fixed)
	agentsText := "# Agents 记忆\n" + strings.Repeat("α", 20500)
	put(t, filepath.Join(arch, "AGENTS.md"), agentsText, nil)
	res2 := ArchiveOversized(filepath.Join(arch, "AGENTS.md"), fixed)
	indexRaw, err := os.ReadFile(filepath.Join(arch, IndexName))
	if err != nil {
		t.Fatalf("INDEX.md not written: %v", err)
	}
	archivedMem, _ := os.ReadFile(filepath.Join(arch, "MEMORY.20270101-120000.archive.md"))
	archivedAgents, _ := os.ReadFile(filepath.Join(arch, "AGENTS.20270101-120000.archive.md"))
	originalAfter, _ := os.ReadFile(filepath.Join(arch, "MEMORY.md"))
	info, _ := os.Stat(filepath.Join(arch, "MEMORY.md"))
	agentsInfo, _ := os.Stat(filepath.Join(arch, "AGENTS.md"))
	gotArchive := map[string]any{
		"result1": res1, "res_small": resSmall, "result2": res2,
		"index_content": string(indexRaw), "archived_same": string(archivedMem) == memText,
		"archived_agents_same": string(archivedAgents) == agentsText, "original_bytes": info.Size(),
		"original_intact": string(originalAfter) == memText, "agents_bytes": agentsInfo.Size(),
	}
	if got := normalizeAgainst(t, gotArchive, f.reps); !reflect.DeepEqual(got, golden["archive"]) {
		t.Errorf("archive differs:\n got: %#v\nwant: %#v", got, golden["archive"])
	}
}

func TestReadBlockMatchesLegacy(t *testing.T) {
	f := newStoreFixture(t)
	rd := filepath.Join(f.root, "read")
	put(t, filepath.Join(rd, "plain.md"), "# Title\n\nno section here\n", nil)
	put(t, filepath.Join(rd, "withsec.md"), "Intro\n## 记忆（网关维护）\n\nold block line1\nold block line2\n\n## Other\nrest\n", nil)
	put(t, filepath.Join(rd, "secend.md"), "A\n## 记忆（网关维护）\n\nbody at end\n", nil)
	put(t, filepath.Join(rd, "envelope.md"), legacyEnvelope, nil)
	put(t, filepath.Join(rd, "envelopeBad.md"), "<!-- RAW_JSON_START\n{not json}\nRAW_JSON_END -->\n## 记忆（网关维护）\n\nmd fallback\n", nil)
	put(t, filepath.Join(rd, "envelopeMdSection.md"), "<!-- RAW_JSON_START\n{\"uid\":\"u\",\"memoryBlock\":\"from envelope\"}\nRAW_JSON_END -->\n## 记忆（网关维护）\n\nfrom md\n", nil)
	reads := map[string]any{}
	for _, name := range []string{"plain.md", "withsec.md", "secend.md", "envelope.md", "envelopeBad.md", "envelopeMdSection.md"} {
		path := filepath.Join(rd, name)
		reads[name] = map[string]any{
			"sniff": ReadBlock(path, ""), "markdown": ReadBlock(path, "markdown"), "profile": ReadBlock(path, "profile"),
		}
	}
	reads["missing"] = map[string]any{"sniff": ReadBlock(filepath.Join(rd, "nope.md"), "")}
	if got := normalizeAgainst(t, reads, f.reps); !reflect.DeepEqual(got, loadStoreGolden(t)["reads"]) {
		t.Errorf("reads differ:\n got: %#v\nwant: %#v", got, loadStoreGolden(t)["reads"])
	}
}

func TestWriteBlockMatchesLegacy(t *testing.T) {
	f := newStoreFixture(t)
	timeNow = func() time.Time { return time.Date(2027, 1, 1, 4, 0, 0, 0, time.UTC) }
	wr := filepath.Join(f.root, "writes")
	if err := os.MkdirAll(wr, 0o755); err != nil {
		t.Fatal(err)
	}
	writes := map[string]any{}
	record := func(name, path, text, uid, storage string) {
		originalRaw, originalErr := os.ReadFile(path)
		res := WriteBlock(path, text, uid, storage)
		contentRaw, contentErr := os.ReadFile(path)
		backupRaw, backupErr := os.ReadFile(path + ".bak")
		entry := map[string]any{"result": res, "newline_count": -1}
		if originalErr == nil {
			entry["original"] = string(originalRaw)
		} else {
			entry["original"] = nil
		}
		if contentErr == nil {
			entry["content"] = string(contentRaw)
			entry["newline_count"] = bytes.Count(contentRaw, []byte("\r\n"))
		} else {
			entry["content"] = nil
		}
		if backupErr == nil {
			entry["backup"] = string(backupRaw)
		} else {
			entry["backup"] = nil
		}
		writes[name] = entry
	}
	mdNew := filepath.Join(wr, "md_new.md")
	put(t, mdNew, "Intro line\n\n## Operator Section\nkeep me\n", nil)
	record("md_new", mdNew, "first memory\nline two", "", "")
	mdPlain := filepath.Join(wr, "md_plain.md")
	put(t, mdPlain, "Just some text", nil)
	record("md_plain", mdPlain, "only block", "", "")
	mdReplace := filepath.Join(wr, "md_replace.md")
	put(t, mdReplace, "Top\n\n## 记忆（网关维护）\n\nold\n\n## Bottom\nbottom text\n", nil)
	record("md_replace", mdReplace, "new body", "", "")
	profileSniff := filepath.Join(wr, "u7_memory.md")
	put(t, profileSniff, legacyEnvelope, nil)
	record("profile_sniff", profileSniff, "fresh profile block <tag> & \"quotes\" 中文", "", "")
	profileUID := filepath.Join(wr, "u8_memory.md")
	put(t, profileUID, legacyEnvelope, nil)
	record("profile_uid", profileUID, "explicit uid body", "custom-uid", "profile")
	profileForced := filepath.Join(wr, "u9_memory.md")
	put(t, profileForced, "# plain old\n", nil)
	record("profile_forced", profileForced, "forced profile on plain file", "", "profile")
	mdOnEnvelope := filepath.Join(wr, "md_on_envelope.md")
	put(t, mdOnEnvelope, legacyEnvelope, nil)
	record("md_on_envelope", mdOnEnvelope, "gateway section on envelope", "", "markdown")
	record("missing", filepath.Join(wr, "missing.md"), "nope", "", "")

	got := normalizeAgainst(t, writes, f.reps)
	if want := loadStoreGolden(t)["writes"]; !reflect.DeepEqual(got, want) {
		for name, wantEntry := range want.(map[string]any) {
			gotEntry := got.(map[string]any)[name]
			if !reflect.DeepEqual(gotEntry, wantEntry) {
				t.Errorf("write %s differs:\n got: %#v\nwant: %#v", name, gotEntry, wantEntry)
			}
		}
	}
	// The rewritten envelope round-trips through ReadBlock.
	if gotBody := ReadBlock(profileSniff, ""); gotBody != "fresh profile block <tag> & \"quotes\" 中文" {
		t.Errorf("profile round-trip = %q", gotBody)
	}
	// Markdown files stay LF-only: the client wrote LF and Windows must not
	// translate the newlines.
	if raw, _ := os.ReadFile(mdReplace); bytes.Contains(raw, []byte("\r\n")) {
		t.Error("markdown write translated newlines to CRLF")
	}
}

func TestMemoryConstantsAndFallbackDir(t *testing.T) {
	f := newStoreFixture(t)
	reasonsKeys := make([]string, 0, len(NoMemoryReasons))
	for key := range NoMemoryReasons {
		reasonsKeys = append(reasonsKeys, key)
	}
	sort.Strings(reasonsKeys)
	got := map[string]any{
		"reasons_keys": reasonsKeys, "reasons": NoMemoryReasons, "platforms": MemoryPlatforms,
		"no_memory": NoMemoryPlatforms, "archive_chars": ArchiveChars, "fallback_dir_ok": true,
	}
	dir, ok := EnsureFallbackDir()
	if !ok {
		t.Fatal("EnsureFallbackDir failed")
	}
	got["fallback_dir"] = dir
	info, err := os.Stat(dir)
	got["fallback_exists"] = err == nil && info.IsDir()
	if normalized := normalizeAgainst(t, got, f.reps); !reflect.DeepEqual(normalized, loadStoreGolden(t)["misc"]) {
		t.Errorf("misc differs:\n got: %#v\nwant: %#v", normalized, loadStoreGolden(t)["misc"])
	}
	// Layout metadata carried for the console: storage and evidence tag.
	for platform, want := range map[string]string{"workbuddy": "markdown", "zcode": "markdown", "qoder": "markdown"} {
		layout, ok := LayoutFor(platform)
		if !ok || layout.Storage != want || layout.Basis == "" {
			t.Errorf("layout %s storage=%q basis-empty=%v", platform, layout.Storage, layout.Basis == "")
		}
	}
}
