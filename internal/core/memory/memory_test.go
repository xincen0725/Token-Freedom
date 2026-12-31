package memory

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixedDate() time.Time { return time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC) }

func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func TestPlatformListMatchesMeasuredSplit(t *testing.T) {
	if got := strings.Join(MemoryPlatforms, ","); got != "workbuddy,zcode,qoder" {
		t.Fatalf("memory platforms = %s", got)
	}
	if got := strings.Join(NoMemoryPlatforms, ","); got != "codearts,grok,kiro,orca,trae,minimax,vibe" {
		t.Fatalf("no-memory platforms = %s", got)
	}
	if len(MemoryPlatforms)+len(NoMemoryPlatforms) != 10 {
		t.Fatalf("platform split covers %d, want 10", len(MemoryPlatforms)+len(NoMemoryPlatforms))
	}
	for _, platform := range MemoryPlatforms {
		if _, ok := LayoutFor(platform); !ok {
			t.Errorf("layout missing for %s", platform)
		}
	}
	for _, platform := range NoMemoryPlatforms {
		if _, ok := LayoutFor(platform); ok {
			t.Errorf("layout unexpectedly present for %s", platform)
		}
	}
}

func TestPathsAreRelativeAndProjectScoped(t *testing.T) {
	paths := MemoryPaths("", "", fixedDate())
	if paths.Project != ".workbuddy/memory/MEMORY.md" {
		t.Fatalf("project = %q", paths.Project)
	}
	if paths.Today != ".workbuddy/memory/2026-12-05.md" {
		t.Fatalf("today = %q", paths.Today)
	}
	if strings.HasPrefix(paths.Project, "/") || strings.HasPrefix(paths.Today, "/") {
		t.Fatal("model-facing paths must be relative")
	}
}

func TestSystemMemoryDefaultsToPerAccountProfile(t *testing.T) {
	t.Setenv("APIHUB_CLIENT_HOME", t.TempDir())
	paths := MemoryPaths("", "", fixedDate())
	if !strings.HasPrefix(paths.System, "~") {
		t.Fatalf("system = %q", paths.System)
	}
	if paths.System != "~/.workbuddy/user-*-personal/MEMORY.md" && paths.System != "~/.workbuddy-ai/user-*-personal/MEMORY.md" {
		t.Fatalf("system = %q", paths.System)
	}
}

func TestInternationalRootUsedWhenDomesticAbsent(t *testing.T) {
	home := t.TempDir()
	intl := filepath.Join(home, ".workbuddy-ai", "user-xyz-personal")
	if err := os.MkdirAll(intl, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(intl, "MEMORY.md"), []byte("## 身份\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APIHUB_CLIENT_HOME", home)
	paths := MemoryPaths("", "", fixedDate())
	if paths.System != "~/.workbuddy-ai/user-*-personal/MEMORY.md" {
		t.Fatalf("system = %q", paths.System)
	}
}

func TestInstructionsReadSystemThenTodayThenProject(t *testing.T) {
	paths := MemoryPaths("", "", fixedDate())
	text := Instructions(paths, FallbackPaths(fixedDate()), ArchiveChars, 4000)
	systemIndex := strings.Index(text, "系统级记忆")
	todayIndex := strings.Index(text, "当天记忆")
	projectIndex := strings.Index(text, "项目记忆")
	if systemIndex < 0 || todayIndex < 0 || projectIndex < 0 || !(systemIndex < todayIndex && todayIndex < projectIndex) {
		t.Fatalf("lookup order wrong: %d %d %d", systemIndex, todayIndex, projectIndex)
	}
	for _, want := range []string{"1. 系统级记忆", "2. 当天记忆", "3. 项目记忆", paths.Project, paths.Today, paths.System, "只追加"} {
		if !strings.Contains(text, want) {
			t.Errorf("instructions missing %q", want)
		}
	}
	if strings.Contains(text, "\\") {
		t.Error("instructions contain a backslash path separator")
	}
}

func TestInstructionsStayUnderTheCap(t *testing.T) {
	paths := MemoryPaths("", "", fixedDate())
	text := Instructions(paths, FallbackPaths(fixedDate()), ArchiveChars, 200)
	if len([]rune(text)) > 200 {
		t.Fatalf("rune length = %d, want <= 200", len([]rune(text)))
	}
}

func TestEachClientIsToldItsOwnPaths(t *testing.T) {
	fallback := FallbackPaths(fixedDate())
	bodies := map[string]string{}
	for _, platform := range MemoryPlatforms {
		bodies[platform] = Instructions(MemoryPaths(platform, "", fixedDate()), fallback, ArchiveChars, 4000)
	}
	if !strings.Contains(bodies["workbuddy"], ".workbuddy/memory") {
		t.Error("workbuddy body missing its memory dir")
	}
	if !strings.Contains(bodies["zcode"], "~/.zcode/AGENTS.md") {
		t.Error("zcode body missing its AGENTS.md")
	}
	if !strings.Contains(bodies["qoder"], "`AGENTS.md`") {
		t.Error("qoder body missing its AGENTS.md")
	}
	needles := map[string]string{
		".workbuddy/memory":  "workbuddy",
		"~/.zcode/AGENTS.md": "zcode",
		"~/.qoder/AGENTS.md": "qoder",
	}
	for platform, body := range bodies {
		for needle, owner := range needles {
			if owner == platform {
				continue
			}
			for _, line := range strings.Split(body, "\n") {
				if strings.Contains(line, needle) && !strings.Contains(line, "不要") {
					t.Errorf("%s mentions %s's path without warning: %s", platform, owner, line)
				}
			}
		}
	}
}

func TestFallbackAndArchiveRules(t *testing.T) {
	fallback := FallbackPaths(fixedDate())
	if fallback.Project != "memory/PROJECT.md" || fallback.Today != "memory/2026-12-05.md" || fallback.System != "memory/SYSTEM.md" {
		t.Fatalf("fallback = %+v", fallback)
	}
	if filepath.IsAbs(fallback.Project) {
		t.Fatal("fallback path must be relative")
	}
	text := Instructions(MemoryPaths("", "", fixedDate()), fallback, ArchiveChars, 4000)
	for _, want := range []string{"以上都找不到时", "只在上面这些都不存在时用", "20000 字符", ".archive.md", "INDEX.md", "当天记忆不受此限", "原封不动保留", "默认只读", "不要主动改"} {
		if !strings.Contains(text, want) {
			t.Errorf("instructions missing %q", want)
		}
	}
	for _, old := range []string{"追加进 `~/.workbuddy/MEMORY.md`", "跨项目都成立的偏好 / 规矩，追加进"} {
		if strings.Contains(text, old) {
			t.Errorf("stale write permission text present: %q", old)
		}
	}
}

func TestNeutralInstructionsKeepGlobalFilesReadOnly(t *testing.T) {
	text := NeutralInstructions(0)
	for _, want := range []string{"记忆维护", "AGENTS.md", "只读的底座", "不要写", "项目级"} {
		if !strings.Contains(text, want) {
			t.Errorf("neutral instructions missing %q", want)
		}
	}
	for _, banned := range []string{".workbuddy/memory", "~/.workbuddy"} {
		if strings.Contains(text, banned) {
			t.Errorf("neutral instructions name a concrete path %q", banned)
		}
	}
}

func TestOracleTextHashesMatchLegacy(t *testing.T) {
	t.Setenv("APIHUB_CLIENT_HOME", t.TempDir())
	today := fixedDate()
	fallback := FallbackPaths(today)
	want := map[string]string{
		"workbuddy": "24205aa03879d6a4777b63ef8286186dfbecb8ebb9b6170eb9ac0eee5c53d843",
		"zcode":     "2d26294277506ff87376d0cc0408a0b2e4e3c479dcd3acba3bd8098d6171d6fd",
		"qoder":     "1c2f7e45b424bbb571fa6b2ebaae4d8ee9158e7ae5be7d481a8fcab9b766c78d",
	}
	for platform, expected := range want {
		text := Instructions(MemoryPaths(platform, "", today), fallback, ArchiveChars, 4000)
		if got := sha256Hex(text); got != expected {
			t.Errorf("%s text hash = %s, want %s\n--- text ---\n%s", platform, got, expected, text)
		}
	}
	if got := sha256Hex(NeutralInstructions(0)); got != "ce3d803c33eea84fddef74fe94c81639c8c4763c80df5e4b404840dac744f624" {
		t.Errorf("neutral hash = %s", got)
	}
}
