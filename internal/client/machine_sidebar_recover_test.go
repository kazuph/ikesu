package client

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/kazuph/ikesu/internal/config"
	"github.com/kazuph/ikesu/internal/endpoint"
	"github.com/kazuph/ikesu/internal/machine"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/render"
	"github.com/kazuph/ikesu/internal/tui"
)

func serveFakeRemoteEndpoint(t *testing.T, label string) io.ReadWriteCloser {
	t.Helper()
	clientSide, serverSide := net.Pipe()
	t.Cleanup(func() {
		_ = clientSide.Close()
		_ = serverSide.Close()
	})
	go func() {
		defer serverSide.Close()
		r := bufio.NewReader(serverSide)
		if _, err := r.ReadBytes('\n'); err != nil {
			return
		}
		ack := msg{Type: "welcome", Peer: endpoint.Current()}
		data, err := json.Marshal(ack)
		if err != nil {
			return
		}
		if _, err := serverSide.Write(append(data, '\n')); err != nil {
			return
		}
		st := model.New(t.TempDir(), 120, 45)
		st.Workspaces[0].Name = label + "-ws"
		snap := render.Input{State: st}
		var enc endpoint.SnapshotEncoder
		rawSnap, err := enc.Encode(snap)
		if err != nil {
			return
		}
		frame := msg{Type: "snapshot", Data: base64.StdEncoding.EncodeToString(rawSnap)}
		frameBytes, err := json.Marshal(frame)
		if err != nil {
			return
		}
		if _, err := serverSide.Write(append(frameBytes, '\n')); err != nil {
			return
		}
		// Keep reading until the client disconnects.
		for {
			if _, err := r.ReadBytes('\n'); err != nil {
				return
			}
		}
	}()
	return clientSide
}

func newSidebarRecoverHarness(t *testing.T) (*machineClient, machine.Catalog, machine.Profile, *os.File) {
	t.Helper()
	t.Setenv("IKESU_STATE_DIR", t.TempDir())
	out, err := os.CreateTemp(t.TempDir(), "viewer")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	cfg := config.Config{}
	cfg.UI.MachineSidebarStyle = "bands"
	m := &machineClient{
		session:  "sidebar-recover-test",
		active:   "local",
		out:      out,
		ctx:      ctx,
		events:   make(chan endpointEvent, 16),
		settings: &localSettings{config: &cfg},
		size:     tui.Winsize{Cols: 120, Rows: 45},
		endpoints: map[string]*managedEndpoint{
			"local": {
				profile:  machine.Profile{ID: "local", Label: "Local", Enabled: true},
				snapshot: &render.Input{State: model.New(t.TempDir(), 120, 45)},
			},
		},
	}
	t.Cleanup(func() { cancel(); m.workers.Wait() })
	m.forms = tui.NewMachineForms(ctx, m.catalogPath(), nil)
	t.Cleanup(m.forms.Close)

	catalog := machine.Catalog{Path: m.catalogPath()}
	profile, err := catalog.AddVerified("mini", "Mac mini", "default")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.Change(profile.ID, "disable", "", nil); err != nil {
		t.Fatal(err)
	}
	if err := m.refreshMachineCatalog(); err != nil {
		t.Fatal(err)
	}
	return m, catalog, profile, out
}

func findMachineButton(t *testing.T, m *machineClient, id string) render.MachineHit {
	t.Helper()
	for _, hit := range m.sidebar.Hits {
		if hit.Machine == id && hit.IsHeaderButton() {
			return hit
		}
	}
	t.Fatalf("missing header button for %s in hits %+v", id, m.sidebar.Hits)
	return render.MachineHit{}
}

func clickButton(t *testing.T, m *machineClient, hit render.MachineHit) {
	t.Helper()
	for _, suffix := range []string{"M", "m"} {
		raw := fmt.Sprintf("\x1b[<0;%d;%d%s", hit.Rect.X+1, hit.Rect.Y+1, suffix)
		if err := m.input(mouseEvent(t, raw)); err != nil {
			t.Fatal(err)
		}
	}
}

func pumpUntil(t *testing.T, m *machineClient, desc string, cond func() bool) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for !cond() {
		select {
		case ev := <-m.events:
			m.event(ev)
		case <-deadline:
			t.Fatalf("timed out waiting for %s", desc)
		}
	}
}

func TestSidebarConnectRecoversStoppedRemote(t *testing.T) {
	m, _, profile, _ := newSidebarRecoverHarness(t)
	var serverRunning atomic.Bool
	var openCalls, recoverCalls atomic.Int32

	m.openRemote = func(p machine.Profile, _ func(string)) (io.ReadWriteCloser, error) {
		openCalls.Add(1)
		if !serverRunning.Load() {
			return nil, errors.New("ssh: exit status 1: ikesu: remote endpoint server unavailable: dial unix /Users/test/.local/state/ikesu/default/ikesu.sock: connect: connection refused")
		}
		return serveFakeRemoteEndpoint(t, p.Label), nil
	}
	m.recoverRemote = func(_ context.Context, p machine.Profile, _ string) error {
		recoverCalls.Add(1)
		if p.ID != profile.ID {
			return fmt.Errorf("unexpected profile %s", p.ID)
		}
		serverRunning.Store(true)
		return nil
	}

	btn := findMachineButton(t, m, profile.ID)
	if !btn.Connect {
		t.Fatalf("initial button = %+v, want [connect]", btn)
	}
	clickButton(t, m, btn)

	remote := m.endpoints[profile.ID]
	pumpUntil(t, m, "remote online after recover", func() bool {
		return remote.status == "online" && remote.connection != nil && remote.snapshot != nil
	})
	if recoverCalls.Load() != 1 || openCalls.Load() != 2 {
		t.Fatalf("openCalls=%d recoverCalls=%d, want 2 and 1", openCalls.Load(), recoverCalls.Load())
	}
	if remote.connectFailed {
		t.Fatal("connectFailed remained true after recovery")
	}
	afterBtn := findMachineButton(t, m, profile.ID)
	if !afterBtn.New {
		t.Fatalf("online button = %+v, want [new]", afterBtn)
	}
}

func TestSidebarConnectFailureShowsReasonAndAllowsRetry(t *testing.T) {
	m, _, profile, out := newSidebarRecoverHarness(t)
	var mu sync.Mutex
	allowStart := false
	serverRunning := false
	var recoverCalls atomic.Int32

	m.openRemote = func(p machine.Profile, _ func(string)) (io.ReadWriteCloser, error) {
		mu.Lock()
		running := serverRunning
		mu.Unlock()
		if !running {
			return nil, errors.New("ssh: exit status 1: ikesu: remote endpoint server unavailable: dial unix /tmp/ikesu.sock: connect: connection refused")
		}
		return serveFakeRemoteEndpoint(t, p.Label), nil
	}
	m.recoverRemote = func(_ context.Context, _ machine.Profile, _ string) error {
		recoverCalls.Add(1)
		mu.Lock()
		defer mu.Unlock()
		if !allowStart {
			return errors.New("start mini: remote binary missing")
		}
		serverRunning = true
		return nil
	}

	btn := findMachineButton(t, m, profile.ID)
	if !btn.Connect {
		t.Fatalf("initial button = %+v, want [connect]", btn)
	}
	clickButton(t, m, btn)

	remote := m.endpoints[profile.ID]
	pumpUntil(t, m, "connect failure returns to disconnected with reason", func() bool {
		return remote.connectFailed && remote.status == "disconnected"
	})
	if !remote.autoDisconnected || !strings.Contains(remote.reason, "remote binary missing") {
		t.Fatalf("unexpected failure state: %+v", remote)
	}
	if m.machineToast == nil || !strings.Contains(m.machineToast.Body, "remote binary missing") {
		t.Fatalf("toast did not report failure reason: %+v", m.machineToast)
	}
	drawn, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	plain := ansi.Strip(string(drawn))
	if !strings.Contains(plain, "remote binary missing") {
		t.Fatalf("sidebar did not render failure reason:\n%s", plain)
	}
	retryBtn := findMachineButton(t, m, profile.ID)
	if !retryBtn.Connect {
		t.Fatalf("failed connect did not keep [connect] button for retry: %+v", retryBtn)
	}

	// Now fix the remote and retry from the exact same [connect] button.
	mu.Lock()
	allowStart = true
	mu.Unlock()
	clickButton(t, m, retryBtn)

	pumpUntil(t, m, "retry succeeds and goes online", func() bool {
		return remote.status == "online" && remote.connection != nil && remote.snapshot != nil
	})
	if recoverCalls.Load() != 2 || remote.connectFailed {
		t.Fatalf("recoverCalls=%d connectFailed=%v, want 2 and false", recoverCalls.Load(), remote.connectFailed)
	}
}

func TestSidebarNormalConnectAndDisconnectUnchanged(t *testing.T) {
	m, catalog, profile, _ := newSidebarRecoverHarness(t)
	var recoverCalls atomic.Int32

	m.openRemote = func(p machine.Profile, _ func(string)) (io.ReadWriteCloser, error) {
		return serveFakeRemoteEndpoint(t, p.Label), nil
	}
	m.recoverRemote = func(_ context.Context, _ machine.Profile, _ string) error {
		recoverCalls.Add(1)
		return nil
	}

	// Normal connect when remote is already running must not invoke recover.
	btn := findMachineButton(t, m, profile.ID)
	if !btn.Connect {
		t.Fatalf("initial button = %+v, want [connect]", btn)
	}
	clickButton(t, m, btn)

	remote := m.endpoints[profile.ID]
	pumpUntil(t, m, "normal connect online", func() bool {
		return remote.status == "online" && remote.connection != nil && remote.snapshot != nil
	})
	if recoverCalls.Load() != 0 {
		t.Fatalf("recoverRemote called %d times on normal connect, want 0", recoverCalls.Load())
	}

	// Disconnect via catalog disable (matching right-click disconnect / CLI) returns to [connect].
	if _, err := catalog.Change(profile.ID, "disable", "", nil); err != nil {
		t.Fatal(err)
	}
	if err := m.refreshMachineCatalog(); err != nil {
		t.Fatal(err)
	}
	if remote.status != "disconnected" || remote.connection != nil || remote.connectFailed {
		t.Fatalf("unexpected state after disconnect: %+v", remote)
	}
	afterDisconnect := findMachineButton(t, m, profile.ID)
	if !afterDisconnect.Connect {
		t.Fatalf("disconnected button = %+v, want [connect]", afterDisconnect)
	}

	// Background catalog enable (not clicking [connect]) must not auto-start a stopped remote.
	m.openRemote = func(_ machine.Profile, _ func(string)) (io.ReadWriteCloser, error) {
		return nil, errors.New("ssh: exit status 1: ikesu: remote endpoint server unavailable: dial unix /tmp/ikesu.sock: connect: connection refused")
	}
	if _, err := catalog.Change(profile.ID, "enable", "", nil); err != nil {
		t.Fatal(err)
	}
	if err := m.refreshMachineCatalog(); err != nil {
		t.Fatal(err)
	}
	pumpUntil(t, m, "background enable enters reconnecting without recover", func() bool {
		return remote.status == "reconnecting"
	})
	if recoverCalls.Load() != 0 {
		t.Fatalf("background catalog reload called recoverRemote %d times, want 0", recoverCalls.Load())
	}
	// Clicking [disconnect] while reconnecting stops it cleanly and restores [connect].
	discBtn := findMachineButton(t, m, profile.ID)
	if !discBtn.Disconnect {
		t.Fatalf("reconnecting button = %+v, want [disconnect]", discBtn)
	}
	clickButton(t, m, discBtn)
	if remote.status != "disconnected" || remote.profile.Enabled {
		t.Fatalf("disconnect while reconnecting failed: %+v", remote)
	}
	if !findMachineButton(t, m, profile.ID).Connect {
		t.Fatal("missing [connect] after clicking [disconnect]")
	}
}
