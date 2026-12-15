package server

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/runtime"
	"github.com/kazuph/ikesu/internal/teststate"
)

// pane.list observes every pane's processes. On a loaded machine one scan
// took seconds (app-loop stall stacks, 2026-12-15: paneList → paneInfo →
// PollProcess), and the loop could not draw or answer meanwhile. The scan
// must run before the request enters the loop, and the reply must still
// carry its observation.
func TestPaneListProcessScanRunsOffAppLoop(t *testing.T) {
	teststate.Lock(t)
	teststate.Setenv(t, "SHELL", "/bin/sh")
	s := newTestServer(t, "pane-list-offloop")
	pid := int(s.app.State().FocusedPane())
	p, err := s.sup.SpawnWith(pid, t.TempDir(), 80, 24, nil, []string{"/bin/sh", "-c", "printf LIST_READY; exec /bin/sleep 60"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.sup.KillAll()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(p.ScreenText(), "LIST_READY") {
		if time.Now().After(deadline) {
			t.Fatal("pane not ready")
		}
		time.Sleep(10 * time.Millisecond)
	}

	const scan = 600 * time.Millisecond
	started := make(chan struct{})
	var once sync.Once
	var polled atomic.Int32
	original := pollPaneProcess
	pollPaneProcess = func(p *runtime.Pane) {
		once.Do(func() { close(started) })
		time.Sleep(scan)
		original(p)
		polled.Add(1)
	}
	defer func() { pollPaneProcess = original }()

	appDone := make(chan struct{})
	go func() { s.app.Run(); close(appDone) }()
	defer func() { s.app.Stop(); <-appDone }()

	reply := make(chan api.Response, 1)
	go func() {
		reply <- s.dispatchContext(context.Background(), &api.Request{ID: "list", Method: api.MethodPaneList, Params: api.MarshalParams(api.PaneListParams{})})
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("pane.list never observed the pane")
	}
	begin := time.Now()
	s.app.Do(func() {})
	loopWait := time.Since(begin)
	var resp api.Response
	select {
	case resp = <-reply:
	case <-time.After(10 * time.Second):
		t.Fatal("pane.list did not answer")
	}
	listTime := time.Since(begin)
	t.Logf("pane.list with a %v process scan: app loop job waited %v, reply after %v", scan, loopWait, listTime)
	if loopWait > scan/3 {
		t.Fatalf("app loop waited %v behind a %v process scan", loopWait, scan)
	}
	if resp.Err != nil {
		t.Fatalf("pane.list: %+v", resp.Err)
	}
	if polled.Load() != 1 {
		t.Fatalf("pane.list observed %d panes, want 1 before its reply", polled.Load())
	}
	var list api.PaneListResult
	if err := json.Unmarshal(resp.Result, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Panes) != 1 || list.Panes[0].PaneID != fmtPaneID(pid) {
		t.Fatalf("panes = %+v, want %s", list.Panes, fmtPaneID(pid))
	}
	if sn := p.Snapshot(); sn.ProcName != "sleep" {
		t.Fatalf("observed program = %q, want sleep", sn.ProcName)
	}
}
