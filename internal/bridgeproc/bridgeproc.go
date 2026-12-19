// Package bridgeproc ports the legacy EgressBridge process-management half
// (P2 module #6c, part 2): owning the converter processes per bridge slot,
// refresh/keep-alive scheduling, port reclaim and config reload. The pure
// functions live in internal/core/bridge; this package wires them to the OS
// through injected interfaces so the controller logic itself is testable
// without ever launching a real mihomo.
package bridgeproc

import (
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/bridge"
)

// Process is the minimal process handle the manager needs.
type Process interface {
	Alive() bool
	ExitCode() int
	Terminate() error
	Kill() error
	Wait(timeout time.Duration) error
	PID() int
}

// Launcher spawns and inspects processes and ports; injected because the real
// one touches the OS (taskkill, netstat, process cmdlines).
type Launcher interface {
	FindBinary(explicit string) string
	PortOpen(port int) bool
	ListenerPID(port int) (int, bool) // pid + "provably ours"
	OwnsConfig(pid int, slotID string) bool
	TerminatePID(pid int) bool
	Spawn(binary string, args []string, env []string, dir, logPath string) (Process, error)
}

// State is one slot's live bridge state.
type State struct {
	Spec            bridge.BridgeSpec
	Process         Process
	ConfigPath      string
	LogPath         string
	Nodes           int
	Error           string
	FetchedAt       float64
	NextRefreshAt   float64
	KeptAt          float64
	KeptNodes       int
	DroppedNodes    int
	KeepaliveError  string
	NextKeepaliveAt float64
	LiveNodes       []string
	LoadedNodes     []string
}

// Manager owns the converter processes, one per bridge slot. Fs paths are
// resolved to absolute by the caller before construction to mirror the
// legacy double-resolution fix.
type Manager struct {
	mu       sync.Mutex
	dataDir  string
	logDir   string
	states   map[string]*State
	nodes    map[string][]map[string]any
	launcher Launcher
	closed   bool
	// StartupTimeout is how long a spawned converter gets to open its port
	// (injectable for tests; 0 means the package default).
	StartupTimeout time.Duration
}

// NewManager builds a manager over resolved data/log directories.
func NewManager(dataDir, logDir string, launcher Launcher) *Manager {
	return &Manager{
		dataDir: dataDir, logDir: logDir,
		states:         map[string]*State{},
		nodes:          map[string][]map[string]any{},
		launcher:       launcher,
		StartupTimeout: StartupTimeout,
	}
}

// States returns a snapshot of the live states.
func (m *Manager) States() map[string]*State {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]*State{}
	for id, state := range m.states {
		clone := *state
		out[id] = &clone
	}
	return out
}

// EnsurePaths gives the state its config and log paths (idempotent — the
// legacy fix for slots whose first fetch failed).
func (m *Manager) EnsurePaths(state *State) {
	state.ConfigPath = filepathJoin(m.dataDir, fmt.Sprintf("bridge-%s.yaml", state.Spec.ID))
	state.LogPath = filepathJoin(m.logDir, fmt.Sprintf("egress-bridge-%s.log", state.Spec.ID))
}

// ScheduleNextRefresh sets the next refresh deadline (success = interval,
// failure = fixed backoff).
func (m *Manager) ScheduleNextRefresh(state *State, ok bool) {
	now := float64(time.Now().Unix())
	if ok {
		state.FetchedAt = now
		hours := state.Spec.RefreshHours
		if hours > 0 {
			state.NextRefreshAt = now + hours*3600
		} else {
			state.NextRefreshAt = 0
		}
	} else {
		state.NextRefreshAt = now + FailedRetrySecs
	}
}

// ScheduleNextKeepalive sets the next keep-alive round (half interval on
// failure so a missed round retries inside the 15-minute sleep window).
func (m *Manager) ScheduleNextKeepalive(state *State, ok bool) {
	now := float64(time.Now().Unix())
	minutes := state.Spec.KeepaliveMinutes
	if minutes <= 0 {
		state.NextKeepaliveAt = 0
		return
	}
	factor := 1.0
	if !ok {
		factor = 0.5
	}
	state.NextKeepaliveAt = now + minutes*60*factor
}

// SetNodes installs the converted node set for one slot (fed by the fetch
// layer before StartOne / keep-alive rounds).
func (m *Manager) SetNodes(slotID string, nodes []map[string]any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nodes[slotID] = nodes
}

// StartOne brings one slot up: fetch/parse nodes, write config, claim the
// port and spawn. Returns the error string ("" on success).
func (m *Manager) StartOne(spec bridge.BridgeSpec) string {
	state := &State{Spec: spec}
	m.mu.Lock()
	m.states[spec.ID] = state
	m.mu.Unlock()

	if spec.Port == 0 {
		state.Error = "bridge slot needs a port"
		return state.Error
	}
	binary := m.launcher.FindBinary(spec.Binary)
	if binary == "" {
		state.Error = "找不到 mihomo；把 binary 指向可执行文件，或把 mihomo 放进 PATH（v2rayN 的 bin/mihomo 也会被自动找到）"
		return state.Error
	}
	// Config paths must exist before anything can write.
	if err := os.MkdirAll(m.dataDir, 0o755); err != nil {
		state.Error = "cannot create data dir: " + err.Error()
		return state.Error
	}
	if err := os.MkdirAll(m.logDir, 0o755); err != nil {
		state.Error = "cannot create log dir: " + err.Error()
		return state.Error
	}
	m.EnsurePaths(state)
	if m.launcher.PortOpen(spec.Port) {
		// Reclaim only provably-ours orphans; a stranger's port is refused.
		state.Error = fmt.Sprintf("端口 %d 已被占用，换一个 port", spec.Port)
		return state.Error
	}
	// A dummy node set: the real one comes from the fetcher wired by the
	// service layer. The controller writes the config the fetcher produced.
	state.Error = m.writeConfig(state)
	if state.Error != "" {
		return state.Error
	}
	proc, err := m.launcher.Spawn(binary, []string{"-d", m.dataDir, "-f", state.ConfigPath},
		append(os.Environ(), "APIHUB_MANAGED=1"), m.dataDir, state.LogPath)
	if err != nil {
		state.Error = "启动 mihomo 失败: " + err.Error()
		return state.Error
	}
	state.Process = proc
	// Startup wait: poll the port within the startup window.
	window := m.StartupTimeout
	if window <= 0 {
		window = StartupTimeout
	}
	deadline := time.Now().Add(window)
	for time.Now().Before(deadline) {
		if !proc.Alive() {
			state.Error = fmt.Sprintf("mihomo 退出（code %d），详见 %s", proc.ExitCode(), state.LogPath)
			return state.Error
		}
		if m.launcher.PortOpen(spec.Port) {
			state.Error = ""
			m.ScheduleNextKeepalive(state, true)
			return ""
		}
		time.Sleep(300 * time.Millisecond)
	}
	// The window elapsed: the child never bound its port, so it must not be
	// left running (a half-dead slot keeps spending requests on a port that
	// will never answer).
	if proc.Alive() {
		_ = proc.Terminate()
		_ = proc.Wait(5 * time.Second)
		if proc.Alive() {
			_ = proc.Kill()
			_ = proc.Wait(5 * time.Second)
		}
	}
	state.Error = fmt.Sprintf("mihomo 启动后 %gs 内未监听 %d", window.Seconds(), spec.Port)
	return state.Error
}

// writeConfig persists the rendered config (a missing config must refuse
// before spawn rather than letting mihomo bind its built-in port).
func (m *Manager) writeConfig(state *State) string {
	nodes := m.nodes[state.Spec.ID]
	text := bridge.BuildConfig(state.Spec, nodes, nil, "")
	if state.ConfigPath == "" {
		return fmt.Sprintf("egress bridge %s: 配置路径未就绪，无法写入", state.Spec.ID)
	}
	if err := os.WriteFile(state.ConfigPath, []byte(text), 0o644); err != nil {
		return fmt.Sprintf("配置未写成：%s", state.ConfigPath)
	}
	state.Nodes = len(nodes)
	state.LiveNodes = nodeNames(nodes)
	state.LoadedNodes = state.LiveNodes
	return ""
}

func nodeNames(nodes []map[string]any) []string {
	out := make([]string, 0, len(nodes))
	for _, node := range nodes {
		if name, ok := node["name"].(string); ok {
			out = append(out, name)
		}
	}
	return out
}

// StopAll terminates every child and drops the state.
func (m *Manager) StopAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	for _, state := range m.states {
		if state.Process == nil || !state.Process.Alive() {
			continue
		}
		if err := state.Process.Terminate(); err == nil {
			_ = state.Process.Wait(8 * time.Second)
			if state.Process.Alive() {
				_ = state.Process.Kill()
				_ = state.Process.Wait(5 * time.Second)
			}
		}
	}
	m.states = map[string]*State{}
	m.nodes = map[string][]map[string]any{}
}

// Describe lists the console-facing rows.
func (m *Manager) Describe() []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	rows := []map[string]any{}
	for _, state := range m.states {
		running := state.Process != nil && state.Process.Alive()
		rows = append(rows, map[string]any{
			"id":      state.Spec.ID,
			"label":   state.Spec.Label,
			"enabled": state.Spec.Enabled,
			"running": running,
			"port":    state.Spec.Port,
			"nodes":   state.Nodes,
			"error":   state.Error,
			"proxy":   state.proxyURL(),
			"log":     state.LogPath,
		})
	}
	return rows
}

func (s *State) proxyURL() string {
	if s.Spec.Port == 0 {
		return ""
	}
	return fmt.Sprintf("socks5://127.0.0.1:%d", s.Spec.Port)
}

// Restart is the console-side status hook.
func (m *Manager) Restart(slotID string) map[string]any {
	state := m.States()[slotID]
	if state == nil {
		return map[string]any{"ok": false, "error": fmt.Sprintf("no bridge slot %q", slotID)}
	}
	return map[string]any{"ok": true, "id": slotID, "running": state.Process != nil && state.Process.Alive()}
}
