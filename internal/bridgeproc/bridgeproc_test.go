package bridgeproc_test

import (
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/bridgeproc"
	"github.com/xincen0725/token-freedom/internal/core/bridge"
)

// fakeProcess is a scriptable process handle.
type fakeProcess struct {
	alive              bool
	exitCode           int
	pid                int
	terminated, killed bool
}

func (f *fakeProcess) Alive() bool                      { return f.alive }
func (f *fakeProcess) ExitCode() int                    { return f.exitCode }
func (f *fakeProcess) PID() int                         { return f.pid }
func (f *fakeProcess) Terminate() error                 { f.terminated = true; f.alive = false; return nil }
func (f *fakeProcess) Kill() error                      { f.killed = true; f.alive = false; return nil }
func (f *fakeProcess) Wait(timeout time.Duration) error { return nil }

// fakeLauncher is the injected OS surface. autoOpen simulates a converter
// that binds its port once spawned.
type fakeLauncher struct {
	binary     string
	portsOpen  map[int]bool
	autoOpen   bool
	spawned    []*fakeProcess
	spawnErr   error
	terminated []int
}

func (f *fakeLauncher) FindBinary(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if f.binary != "" {
		return f.binary
	}
	return "C:\\mihomo\\mihomo.exe"
}

func (f *fakeLauncher) PortOpen(port int) bool {
	if f.autoOpen && len(f.spawned) > 0 {
		return true
	}
	return f.portsOpen[port]
}
func (f *fakeLauncher) ListenerPID(port int) (int, bool)       { return 0, false }
func (f *fakeLauncher) OwnsConfig(pid int, slotID string) bool { return false }
func (f *fakeLauncher) TerminatePID(pid int) bool {
	f.terminated = append(f.terminated, pid)
	return true
}
func (f *fakeLauncher) Spawn(binary string, args []string, env []string, dir, logPath string) (bridgeproc.Process, error) {
	if f.spawnErr != nil {
		return nil, f.spawnErr
	}
	proc := &fakeProcess{alive: true, pid: 1000 + len(f.spawned)}
	f.spawned = append(f.spawned, proc)
	return proc, nil
}

func baseSpec(port int) bridge.BridgeSpec {
	return bridge.BridgeSpec{ID: "slot-1", Port: port, Enabled: true,
		KeepaliveMinutes: 12.0, ControllerPort: port + 1000}
}

// nodeList is a minimal node set so writeConfig has something to render.
func nodeList() []map[string]any {
	return []map[string]any{{
		"name": "原生地址-01", "type": "ss", "server": "1.1.1.1", "port": 443,
		"cipher": "aes-128-gcm", "password": "p",
	}}
}

func TestStartOneSpawnsAndReportsRunning(t *testing.T) {
	launcher := &fakeLauncher{portsOpen: map[int]bool{}, autoOpen: true}
	manager := bridgeproc.NewManager(t.TempDir(), t.TempDir(), launcher)
	manager.SetNodes("slot-1", nodeList())
	if err := manager.StartOne(baseSpec(17901)); err != "" {
		t.Fatalf("start = %q", err)
	}
	state := manager.States()["slot-1"]
	if state == nil || state.Process == nil || !state.Process.Alive() {
		t.Fatalf("state = %+v", state)
	}
	if !strings.HasSuffix(state.ConfigPath, "bridge-slot-1.yaml") {
		t.Errorf("config path = %q", state.ConfigPath)
	}
	if state.Nodes != 1 {
		t.Errorf("nodes = %d", state.Nodes)
	}
}

func TestMissingConfigIsRefusedInsteadOfBindingTheDefaultPort(t *testing.T) {
	launcher := &fakeLauncher{portsOpen: map[int]bool{17921: false}}
	manager := bridgeproc.NewManager(t.TempDir(), t.TempDir(), launcher)
	// The port never opens after spawn: the slot must not report running.
	manager.StartupTimeout = 50 * time.Millisecond
	manager.SetNodes("slot-1", nodeList())
	err := manager.StartOne(baseSpec(17921))
	if !strings.Contains(err, "未监听") {
		t.Errorf("err = %q", err)
	}
	if len(launcher.spawned) > 0 && launcher.spawned[0].Alive() {
		t.Error("a port that never opens must not report a running slot")
	}
}

func TestPortAlreadyOpenIsRefused(t *testing.T) {
	launcher := &fakeLauncher{portsOpen: map[int]bool{17931: true}}
	manager := bridgeproc.NewManager(t.TempDir(), t.TempDir(), launcher)
	if err := manager.StartOne(baseSpec(17931)); !strings.Contains(err, "已被占用") {
		t.Errorf("err = %q", err)
	}
	if len(launcher.spawned) > 0 {
		t.Error("no process must spawn on an occupied port")
	}
}

func TestScheduleBackoffOnFailure(t *testing.T) {
	manager := bridgeproc.NewManager(t.TempDir(), t.TempDir(), &fakeLauncher{})
	state := &bridgeproc.State{Spec: baseSpec(17941)}
	manager.ScheduleNextRefresh(state, false)
	if state.NextRefreshAt == 0 {
		t.Error("failed refresh must arm a backoff")
	}
	// Success with refresh disabled must clear the deadline.
	state.Spec.RefreshHours = 0
	manager.ScheduleNextRefresh(state, true)
	if state.NextRefreshAt != 0 {
		t.Errorf("next refresh = %v", state.NextRefreshAt)
	}
}

func TestStopAllTerminatesChildren(t *testing.T) {
	launcher := &fakeLauncher{portsOpen: map[int]bool{}, autoOpen: true}
	manager := bridgeproc.NewManager(t.TempDir(), t.TempDir(), launcher)
	manager.SetNodes("slot-1", nodeList())
	if err := manager.StartOne(baseSpec(17951)); err != "" {
		t.Fatalf("start = %q", err)
	}
	manager.StopAll()
	if len(launcher.spawned) > 0 && launcher.spawned[0].Alive() {
		t.Error("child must be dead after StopAll")
	}
	if len(manager.States()) != 0 {
		t.Error("states must clear")
	}
}

func TestRestartHook(t *testing.T) {
	manager := bridgeproc.NewManager(t.TempDir(), t.TempDir(), &fakeLauncher{portsOpen: map[int]bool{}})
	if got := manager.Restart("ghost"); got["ok"] != false {
		t.Errorf("ghost = %v", got)
	}
	if got := manager.Restart("slot-1"); got["ok"] != false {
		t.Errorf("unstarted slot = %v", got)
	}
}

func TestKeepaliveZeroDisables(t *testing.T) {
	manager := bridgeproc.NewManager(t.TempDir(), t.TempDir(), &fakeLauncher{})
	spec := baseSpec(17961)
	spec.KeepaliveMinutes = 0
	state := &bridgeproc.State{Spec: spec}
	manager.ScheduleNextKeepalive(state, true)
	if state.NextKeepaliveAt != 0 {
		t.Errorf("disabled keepalive must not arm: %v", state.NextKeepaliveAt)
	}
}
