// Package memory renders the client-aware memory maintenance instructions and
// resolves each client's memory paths (legacy core/memory.py prompt subset).
//
// One shared layout is wrong for every client but one: WorkBuddy keeps
// ~/.workbuddy/memory with a dated log per day, ZCode keeps a pair of
// AGENTS.md files (user and workspace level), Qoder keeps the workspace-root
// AGENTS.md. A Qoder session told to append to WorkBuddy's folder writes into a
// directory Qoder never reads back. Hence one block per platform, each with its
// own paths, and no block at all for clients that keep no file-based memory.
//
// Only the prompt-facing half of legacy memory.py is ported here (layouts,
// path resolution, instructions, neutral instructions, fallback paths). The
// file write-back / archive / console helpers are not.
package memory

import (
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// ArchiveChars is the profile size above which an oversized profile is assumed
// to be truncated by the client before the model sees it.
const ArchiveChars = 20000

// IndexName is the short index file that points into archives.
const IndexName = "INDEX.md"

// GatewayMemoryDir is the last-resort fallback directory, relative to the
// gateway install root.
const GatewayMemoryDir = "memory"

// minQueryChars etc. are not part of this package.

// Layout describes one client's memory convention in that client's own paths.
type Layout struct {
	Platform      string
	Label         string
	Home          string
	AltHomes      []string
	SystemDir     string
	SystemFile    string
	ProjectDir    string
	ProjectFile   string
	Daily         bool
	WorkspaceHint string
	// Storage is how the file may be written: "markdown" (append/replace only
	// the gateway-owned section) or "profile" (the CLI envelope, rewritten whole).
	Storage string
	// Basis is the evidence tag shown by the console: [obs] read off the
	// client, [inf] inferred from its instructions, [neg] documented negative.
	Basis string
}

// NoMemoryReasons explains, per platform without a file-based memory, why no
// block is sent (legacy NO_MEMORY_REASONS).
var NoMemoryReasons = map[string]string{
	"codearts": "归档未记录可写回的记忆文件",
	"grok":     "归档未记录可写回的记忆文件",
	"kiro":     "steering 文件路径未在本项目归档中核实，暂不发",
	"orca":     "客户端无 system prompt、无记忆子系统（ORCATERM-RE-REPORT.md）",
	"trae":     "记忆由服务端变量注入（enable_inject_chat_memory_variables），无落盘文件",
	"minimax":  "运行态在 ~/.minimax/v2/sqlite/runtime-state.sqlite，归档未见 AGENTS.md / MEMORY.md",
	"vibe":     "归档未记录可写回的记忆文件",
}

var layouts = []Layout{
	{
		Platform:    "workbuddy",
		Label:       "WorkBuddy",
		Home:        ".workbuddy",
		AltHomes:    []string{".workbuddy-ai"},
		SystemDir:   "user-{uid}-personal",
		SystemFile:  "MEMORY.md",
		ProjectDir:  ".workbuddy/memory",
		ProjectFile: "MEMORY.md",
		Daily:       true,
		WorkspaceHint: "会话工作目录＝本次任务的 cwd；未指定工作区时桌面版在 " +
			"`~/.workbuddy/projects/<工作区路径转成的目录名>/`（本机示例 " +
			"`~/.workbuddy/projects/d-Projects-apihubplan/`）",
		Storage: "markdown",
		Basis: "[obs] 两个版本都按账号存放：`~/.workbuddy/user-<uid>-personal/MEMORY.md`（国内版本机 31 KB）、" +
			"`~/.workbuddy-ai/user-<uid>-personal/MEMORY.md`（国际版，本机两个账号目录均有 SOUL/IDENTITY/USER）；" +
			"项目级 `<工作区>/.workbuddy/memory/MEMORY.md` + `<日期>.md`；" +
			"会话级 `~/.workbuddy/projects/<工作区名>/`。" +
			"`~/.workbuddy/MEMORY.md` 是另一份文件、不被注入；" +
			"`~/.workbuddy-ai/memory/<uid>_memory.md` 是外部线路经网关写下的 profile",
	},
	{
		Platform:    "zcode",
		Label:       "ZCode",
		Home:        ".zcode",
		SystemFile:  "AGENTS.md",
		ProjectDir:  ".zcode",
		ProjectFile: "AGENTS.md",
		Daily:       false,
		Storage:     "markdown",
		Basis: "[obs] ZCode 逆向：用户级 `~/.zcode/AGENTS.md` + " +
			"工作区 `<ws>/.zcode/AGENTS.md`" +
			"（zcode-reverse-report.md:85,159）",
	},
	{
		Platform:    "qoder",
		Label:       "Qoder",
		Home:        ".qoder",
		SystemFile:  "AGENTS.md",
		ProjectDir:  ".",
		ProjectFile: "AGENTS.md",
		Daily:       false,
		Storage:     "markdown",
		Basis: "[inf] Qoder 系统提示词把 AGENTS.md 列为 durable instructions" +
			"（QODER-SYSTEM-PROMPT.md）；用户级 `~/.qoder/AGENTS.md` 未实测",
	},
}

// MemoryPlatforms are the clients that keep memory in files they read back,
// in table order. Platforms missing from that table get no memory block.
var MemoryPlatforms = []string{"workbuddy", "zcode", "qoder"}

// NoMemoryPlatforms is the explicit complement for the console / diagnostics.
var NoMemoryPlatforms = []string{"codearts", "grok", "kiro", "orca", "trae", "minimax", "vibe"}

// Layouts returns every memory layout in table order (workbuddy, zcode,
// qoder): the console lists one row per client from this slice.
func Layouts() []Layout {
	return append([]Layout{}, layouts...)
}

// LayoutFor returns the memory layout for platform, or false when the client
// keeps no file-based memory.
func LayoutFor(platform string) (Layout, bool) {
	for _, layout := range layouts {
		if layout.Platform == platform {
			return layout, true
		}
	}
	return Layout{}, false
}

// ClientHome is the home directory client configs are looked up under.
// APIHUB_CLIENT_HOME (the legacy override) lets tests point the lookup at a
// fixture instead of the operator's real profile.
func ClientHome() string {
	if override := os.Getenv("APIHUB_CLIENT_HOME"); override != "" {
		return override
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}

// resolveHome picks the config root that actually holds this client's memory:
// the primary home, then alternatives; falls back to the primary when none
// holds a profile.
func (l Layout) resolveHome() string {
	candidates := make([]string, 0, 1+len(l.AltHomes))
	if l.Home != "" {
		candidates = append(candidates, l.Home)
	}
	for _, alt := range l.AltHomes {
		if alt != "" {
			candidates = append(candidates, alt)
		}
	}
	home := ClientHome()
	for _, candidate := range candidates {
		root := filepath.Join(home, filepath.FromSlash(candidate))
		if l.SystemDir != "" {
			pattern := filepath.Join(root, filepath.FromSlash(strings.ReplaceAll(l.SystemDir, "{uid}", "*")), filepath.FromSlash(l.SystemFile))
			if matches, _ := filepath.Glob(pattern); len(matches) > 0 {
				return candidate
			}
		} else if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(l.SystemFile))); err == nil {
			return candidate
		}
	}
	if len(candidates) > 0 {
		return candidates[0]
	}
	return ""
}

// SystemPath is the model-facing profile path (`~/.workbuddy/user-*-personal/
// MEMORY.md` style).
func (l Layout) SystemPath() string {
	if l.Home == "" {
		return l.ProjectPath()
	}
	home := l.resolveHome()
	if home == "" {
		home = l.Home
	}
	if l.SystemDir != "" {
		return "~/" + path.Join(home, strings.ReplaceAll(l.SystemDir, "{uid}", "*"), l.SystemFile)
	}
	return "~/" + path.Join(home, l.SystemFile)
}

// ProjectPath is the workspace-relative project memory file.
func (l Layout) ProjectPath() string {
	return path.Join(l.ProjectDir, l.ProjectFile)
}

// Paths are the three memory files the model is told about, in lookup order
// (system, today, project). All are relative or `~`-anchored: the model runs on
// the client machine, so an absolute gateway path would be a dead end.
type Paths struct {
	System   string
	Today    string
	Project  string
	Platform string
	Daily    bool
}

// Label is the human client name.
func (p Paths) Label() string {
	if layout, ok := LayoutFor(p.Platform); ok {
		return layout.Label
	}
	return p.Platform
}

// AsDict returns the console-facing map (mirrors legacy MemoryPaths.as_dict).
func (p Paths) AsDict() map[string]string {
	daily := "0"
	if p.Daily {
		daily = "1"
	}
	return map[string]string{
		"system":   p.System,
		"today":    p.Today,
		"project":  p.Project,
		"platform": p.Platform,
		"label":    p.Label(),
		"daily":    daily,
	}
}

// MemoryPaths resolves the three paths for the client this request came from.
// An empty or unknown platform falls back to WorkBuddy. systemMemory is the
// operator's explicit profile override (empty = platform convention). today
// zero means time.Now().
func MemoryPaths(platform, systemMemory string, today time.Time) Paths {
	if today.IsZero() {
		today = time.Now()
	}
	layout, ok := LayoutFor(platform)
	if !ok {
		layout, _ = LayoutFor("workbuddy")
	}
	stamp := today.Format("2006-01-02")
	system := layout.SystemPath()
	if systemMemory != "" {
		system = filepath.ToSlash(systemMemory)
	}
	project := layout.ProjectPath()
	day := project
	if layout.Daily {
		day = path.Join(layout.ProjectDir, stamp+".md")
	}
	return Paths{System: system, Today: day, Project: project, Platform: layout.Platform, Daily: layout.Daily}
}

// FallbackPaths is where memory goes when none of the expected files exist:
// the gateway's own relative memory/ directory.
func FallbackPaths(today time.Time) Paths {
	if today.IsZero() {
		today = time.Now()
	}
	stamp := today.Format("2006-01-02")
	return Paths{
		System:   path.Join(GatewayMemoryDir, "SYSTEM.md"),
		Today:    path.Join(GatewayMemoryDir, stamp+".md"),
		Project:  path.Join(GatewayMemoryDir, "PROJECT.md"),
		Platform: "workbuddy",
		Daily:    true,
	}
}

func show(p string) string { return filepath.ToSlash(p) }

// Instructions renders the block that tells the model where to read and what
// to write: concrete file paths, when to record, what not to record, and the
// read-only rule for the system-level profile.
func Instructions(paths Paths, fallback Paths, archiveChars, maxChars int) string {
	if archiveChars == 0 {
		archiveChars = ArchiveChars
	}
	if maxChars == 0 {
		maxChars = 4000
	}
	system := show(paths.System)
	project := show(paths.Project)
	day := show(paths.Today)
	hint := ""
	if layout, ok := LayoutFor(paths.Platform); ok {
		hint = layout.WorkspaceHint
	}
	fallbackToday := show(fallback.Today)
	fallbackProject := show(fallback.Project)
	fallbackSystem := show(fallback.System)
	fallbackDir := path.Dir(fallbackProject)

	var b strings.Builder
	add := func(part string) { b.WriteString(part) }
	add("## 记忆维护\n")
	add("\n")
	add("你当前运行在 **" + paths.Label() + "** 客户端，记忆只写这个客户端自己的文件；" +
		"不要新建或写入别的客户端的记忆目录（如 `.workbuddy`、`.zcode`）。\n")
	add("\n")
	add("开始任务前，按这个顺序找记忆（存在才读，读不到就跳过，不要报错）：\n")
	add("1. 系统级记忆：`" + system + "`\n")
	add("   （跨项目长期档案，优先级最高）\n")
	if paths.Daily {
		add("2. 当天记忆：`" + day + "`\n")
		if hint == "" {
			hint = "相对会话工作目录"
		}
		add("   （" + hint + "）\n")
		add("3. 项目记忆：`" + project + "`\n")
		add("   （相对项目根目录；项目根 = 指定了工作区就是工作区根，没指定就是会话工作目录）\n")
	} else {
		add("2. 项目记忆：`" + project + "`\n")
		add("   （相对项目根目录；本客户端没有单独的当天记忆文件，今天的过程也追加到这里）\n")
	}
	add("\n")
	add("**以上都找不到时**：在网关目录下新建 `" + fallbackDir + "/`，在其中建当天记忆与项目记忆，照下面的规则写：\n")
	add("- 当天：`" + fallbackToday + "`\n")
	add("- 项目：`" + fallbackProject + "`\n")
	add("- 跨项目结论：`" + fallbackSystem + "`\n")
	add("（这是兜底位置，只在上面这些都不存在时用；有一个存在就写存在的那个。）\n")
	add("\n")
	add("**文件过大被截断时**（系统级 / 项目级超过 " + itoa(archiveChars) + " 字符）：\n")
	add("- 原文件**原封不动保留**，另存一份 `<原名>.<时间戳>.archive.md` 归档；不要删改原文件，不要截断它\n")
	add("- 在同目录维护 `" + IndexName + "`，一行一个归档文件，指向原文件\n")
	add("- 之后的新内容继续追加到原文件；读的时候先读索引，需要细节再打开对应归档，不要整份读入\n")
	if paths.Daily {
		add("- **当天记忆不受此限**：它按天自然淘汰，再大也不用归档\n")
	} else {
		add("- **当天过程不受此限**：它在项目记忆里按日期分组，自然淘汰，再大也不用归档\n")
	}
	add("\n")
	add("结束本轮前，只要本轮**满足任一条**，就必须追加记录：\n")
	add("- 新增或修改了代码、配置、脚本\n")
	add("- 修好了一个 bug，或定位到一个失败根因\n")
	add("- 做了一个技术选型 / 方案取舍\n")
	add("- 踩了坑并得到教训（含「我以为 X，实际 Y」这类纠正）\n")
	add("- 用户明确表达了偏好、规矩或纠正\n")
	add("\n")
	add("记录方式：\n")
	if paths.Daily {
		add("- 当天的过程写进 `" + day + "`，**只追加，不覆盖**，每条带上时间与「做了什么 / 为什么 / 验证结果」\n")
	} else {
		add("- 当天的过程追加进 `" + project + "` 的 `## 近况` 小节，按日期分组，**只追加，不覆盖**，每条带上时间与「做了什么 / 为什么 / 验证结果」\n")
	}
	add("- 跨天仍然成立的结论，追加进 `" + project + "`\n")
	add("\n")
	add("**系统级记忆 `" + system + "` 默认只读，不要主动改。**\n")
	add("- 开工前读它（知道有哪些既有规矩），但**用户没明确说要改系统级 / 全局记忆**，就不写；\n")
	add("- 就算某条结论明显跨项目成立，也只写进项目记忆，并在回复里说一句「建议提升到系统级」，由用户决定；\n")
	add("- 理由：系统级是多会话共用的底座，一次会话顺手改一句，下一轮所有会话的判断都跟着变，而改的人往往只看到一个项目的现场。\n")
	add("- 不要记录：搜索结果的原文、临时路径、工具报错堆栈、本轮没有落地的想法\n")
	add("- 不要凭印象写「已修复 / 已通过」，要写你实际跑过的命令与看到的输出\n")
	add("\n")
	add("如果本轮什么都没改、也没得出结论，就明确说「本轮无新增记忆」，不要凑内容。")
	text := b.String()
	runes := []rune(text)
	if len(runes) > maxChars {
		return string(runes[:maxChars])
	}
	return text
}

// NeutralInstructions is the block for a route whose client is unknown (an
// external sidecar route): it names no directory, asks the model to use the
// client's own instruction file if one exists, and keeps the same behavioural
// half as Instructions.
func NeutralInstructions(maxChars int) string {
	if maxChars == 0 {
		maxChars = 4000
	}
	const text = "## 记忆维护\n" +
		"\n" +
		"你所在的客户端由网关外接线路转发，网关不知道它的记忆目录，" +
		"所以**不要使用任何写死路径**，也不要新建 `.workbuddy` / `.zcode` 这类" +
		"别的客户端的目录。\n" +
		"\n" +
		"开始任务前，先找本客户端自己的项目指令 / 记忆文件（存在才读，" +
		"读不到就跳过，不要报错）：常见名称是工作区根目录下的 `AGENTS.md`、" +
		"`CLAUDE.md`、`CONTEXT.md`，以及客户端自己配置目录下的同名文件。\n" +
		"\n" +
		"**这些读到的都是只读的底座**（人格 / 系统级记忆 / 项目约定）：" +
		"先读懂现状再动手，但**用户没明确说要改它们，就不要写**——" +
		"多会话共用一份，一次顺手改会让所有会话的判断一起变。\n" +
		"\n" +
		"结束本轮前，只要本轮**满足任一条**，就必须追加记录：\n" +
		"- 新增或修改了代码、配置、脚本\n" +
		"- 修好了一个 bug，或定位到一个失败根因\n" +
		"- 做了一个技术选型 / 方案取舍\n" +
		"- 踩了坑并得到教训（含「我以为 X，实际 Y」这类纠正）\n" +
		"- 用户明确表达了偏好、规矩或纠正\n" +
		"\n" +
		"记录方式：\n" +
		"- 写进找到的那个**项目级**文件，**只追加，不覆盖**，" +
		"每条带上时间与「做了什么 / 为什么 / 验证结果」\n" +
		"- 只找到系统级 / 人格文件时，**不要写它们**：在回复里给出结论并说明" +
		"「本轮不写入记忆（只有只读的全局文件，需要我写的话请说明）」\n" +
		"- 一个都找不到时，**不要猜路径**：明确说「本轮不写入记忆（未找到本客户端的记忆文件）」，" +
		"并把结论留在回复里\n" +
		"- 不要记录：搜索结果的原文、临时路径、工具报错堆栈、" +
		"本轮没有落地的想法\n" +
		"- 不要凭印象写「已修复 / 已通过」，要写你实际跑过的命令与看到的输出\n" +
		"\n" +
		"如果本轮什么都没改、也没得出结论，就明确说「本轮无新增记忆」，不要凑内容。"
	runes := []rune(text)
	if len(runes) > maxChars {
		return string(runes[:maxChars])
	}
	return text
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	digits := []byte{}
	for value > 0 {
		digits = append([]byte{byte('0' + value%10)}, digits...)
		value /= 10
	}
	return string(digits)
}
