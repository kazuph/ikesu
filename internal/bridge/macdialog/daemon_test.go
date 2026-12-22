package macdialog

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/bridge/core"
)

type fakeDialogHandle struct {
	linesCh  chan string
	exitedCh chan DialogExit

	mu        sync.Mutex
	responses []map[string]any
	closed    bool
	closeOnce sync.Once
}

func newFakeDialogHandle() *fakeDialogHandle {
	return &fakeDialogHandle{
		linesCh:  make(chan string, 16),
		exitedCh: make(chan DialogExit, 1),
	}
}

func (f *fakeDialogHandle) Lines() <-chan string      { return f.linesCh }
func (f *fakeDialogHandle) Exited() <-chan DialogExit { return f.exitedCh }
func (f *fakeDialogHandle) Respond(msg map[string]any) {
	f.mu.Lock()
	f.responses = append(f.responses, msg)
	f.mu.Unlock()
}
func (f *fakeDialogHandle) Close() {
	f.closeOnce.Do(func() {
		f.mu.Lock()
		f.closed = true
		f.mu.Unlock()
		close(f.linesCh)
		f.exitedCh <- DialogExit{}
		close(f.exitedCh)
	})
}
func (f *fakeDialogHandle) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}
func (f *fakeDialogHandle) emit(v any) {
	b, _ := json.Marshal(v)
	f.linesCh <- string(b)
}
func (f *fakeDialogHandle) finish(err error) {
	f.closeOnce.Do(func() {
		close(f.linesCh)
		f.exitedCh <- DialogExit{Err: err}
		close(f.exitedCh)
	})
}

type fakeClientViews struct {
	mu        sync.Mutex
	displayed bool
	changed   func()
}

func (c *fakeClientViews) Start(changed func()) {
	c.mu.Lock()
	c.changed = changed
	c.mu.Unlock()
}
func (c *fakeClientViews) Stop() {}
func (c *fakeClientViews) Displayed(context.Context, api.Decision, string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.displayed, nil
}
func (c *fakeClientViews) setDisplayed(v bool) {
	c.mu.Lock()
	c.displayed = v
	fn := c.changed
	c.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func sampleDecision(id string) *api.Decision {
	return &api.Decision{
		DecisionID: id,
		Kind:       "agent_prompt",
		Status:     "pending",
		Title:      "Continue deployment?",
		AllowText:  true,
		Origin: &api.DecisionOrigin{
			Agent:  "codex",
			Reason: "screen_prompt",
			PaneID: "p1",
		},
		Options: []api.DecisionOption{
			{ID: "yes", Label: "Yes"},
			{ID: "no", Label: "No"},
		},
	}
}

func TestDaemonBurstAnswerAndSnapshot(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	var answerMu sync.Mutex
	var recordedArgs [][]string

	var spawnMu sync.Mutex
	handles := map[string]*fakeDialogHandle{}
	specs := map[string]core.DialogSpec{}
	spawnCh := make(chan string, 4)

	d := NewDaemon(DaemonOptions{
		Config: Config{
			StateDir:            stateDir,
			PresentDelay:        15 * time.Millisecond,
			LaterDur:            2 * time.Minute,
			AnswerRetryInterval: 20 * time.Millisecond,
			AnswerRetryLimit:    3,
			Version:             "0.4.221",
			Owner:               "owner-1",
			Root:                "/tmp/mac",
		},
		Watch: func(ctx context.Context, _ func(core.WatchEvent)) { <-ctx.Done() },
		RunAnswer: func(_ context.Context, args []string) core.CommandResult {
			answerMu.Lock()
			recordedArgs = append(recordedArgs, args)
			answerMu.Unlock()
			return core.CommandResult{Code: 0}
		},
		SpawnDialog: func(_ string, spec core.DialogSpec) (DialogHandle, error) {
			h := newFakeDialogHandle()
			spawnMu.Lock()
			handles[spec.DecisionID] = h
			specs[spec.DecisionID] = spec
			spawnMu.Unlock()
			spawnCh <- spec.DecisionID
			return h, nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := d.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer d.Stop()

	d.HandleWatchEvent(core.WatchEvent{
		Event:    "created",
		Machine:  core.Machine{ID: "local", Label: "Mac-3"},
		Decision: sampleDecision("d1"),
	})
	d.HandleWatchEvent(core.WatchEvent{
		Event:    "created",
		Machine:  core.Machine{ID: "m2", Label: "mini"},
		Decision: sampleDecision("d2"),
	})

	gotIDs := []string{<-spawnCh, <-spawnCh}
	if !slices.Contains(gotIDs, "d1") || !slices.Contains(gotIDs, "d2") {
		t.Fatalf("unexpected spawned IDs: %v", gotIDs)
	}

	spawnMu.Lock()
	h1 := handles["d1"]
	h2 := handles["d2"]
	s1 := specs["d1"]
	spawnMu.Unlock()

	if s1.DaemonOwner != "owner-1" || s1.ResultPath == "" {
		t.Fatalf("expected daemon owner/result path in spec: %+v", s1)
	}
	winDeadline := time.Now().Add(time.Second)
	for time.Now().Before(winDeadline) && d.Snapshot().Windows < 2 {
		time.Sleep(5 * time.Millisecond)
	}
	st := d.Snapshot()
	if !st.AllMachines || st.Windows != 2 || st.Pending != 2 || st.Version != "0.4.221" {
		t.Fatalf("unexpected snapshot: %+v", st)
	}

	h1.emit(map[string]any{"event": "shown"})
	h1.emit(map[string]any{"result": "answer", "option_ids": []string{"yes"}, "text": "go"})
	h1.finish(nil)
	h2.emit(map[string]any{"result": "later"})
	h2.finish(nil)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		answerMu.Lock()
		n := len(recordedArgs)
		answerMu.Unlock()
		if n == 1 && d.Snapshot().Snoozed == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	answerMu.Lock()
	defer answerMu.Unlock()
	if len(recordedArgs) != 1 {
		t.Fatalf("expected 1 answer call, got %d", len(recordedArgs))
	}
	want := []string{"decision", "answer", "d1", "yes", "--responder", "mac-dialog", "--machine", "local", "--text", "go"}
	if !slices.Equal(recordedArgs[0], want) {
		t.Fatalf("answer args = %v, want %v", recordedArgs[0], want)
	}
}

func TestDaemonClientViewsSuppressionAndMachineReconcile(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	views := &fakeClientViews{displayed: true}
	spawnCh := make(chan string, 4)

	var handleMu sync.Mutex
	var activeHandle *fakeDialogHandle

	var lookupMu sync.Mutex
	lookupStatus := "pending"

	d := NewDaemon(DaemonOptions{
		Config: Config{
			StateDir:     stateDir,
			PresentDelay: 10 * time.Millisecond,
			LaterDur:     time.Minute,
		},
		ClientViews: views,
		Watch:       func(ctx context.Context, _ func(core.WatchEvent)) { <-ctx.Done() },
		GetDecision: func(_ context.Context, _, id string) (api.Decision, error) {
			lookupMu.Lock()
			st := lookupStatus
			lookupMu.Unlock()
			dec := *sampleDecision(id)
			dec.Status = st
			return dec, nil
		},
		SpawnDialog: func(_ string, spec core.DialogSpec) (DialogHandle, error) {
			h := newFakeDialogHandle()
			handleMu.Lock()
			activeHandle = h
			handleMu.Unlock()
			spawnCh <- spec.DecisionID
			return h, nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := d.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer d.Stop()

	d.HandleWatchEvent(core.WatchEvent{
		Event:    "created",
		Machine:  core.Machine{ID: "local", Label: "Mac-3"},
		Decision: sampleDecision("d-vis"),
	})

	// While displayed by focused space, no window opens.
	select {
	case id := <-spawnCh:
		t.Fatalf("unexpected dialog spawn while focused: %s", id)
	case <-time.After(80 * time.Millisecond):
	}

	// Unfocus triggers window presentation.
	views.setDisplayed(false)
	select {
	case id := <-spawnCh:
		if id != "d-vis" {
			t.Fatalf("got %q, want d-vis", id)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for unfocused dialog spawn")
	}
	openDeadline := time.Now().Add(time.Second)
	for time.Now().Before(openDeadline) && d.Snapshot().Windows < 1 {
		time.Sleep(5 * time.Millisecond)
	}

	// Machine down closes dialog cleanly; machine up reconciles resolved decision.
	d.HandleWatchEvent(core.WatchEvent{
		Event:   "machine_down",
		Machine: core.Machine{ID: "local"},
		Reason:  "disconnect",
	})
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		handleMu.Lock()
		h := activeHandle
		handleMu.Unlock()
		if d.Snapshot().Windows == 0 && h != nil && h.isClosed() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	handleMu.Lock()
	wasClosed := activeHandle != nil && activeHandle.isClosed()
	handleMu.Unlock()
	if !wasClosed {
		t.Fatal("expected machine_down to close open handle")
	}

	lookupMu.Lock()
	lookupStatus = "answered"
	lookupMu.Unlock()
	d.HandleWatchEvent(core.WatchEvent{
		Event:   "machine_up",
		Machine: core.Machine{ID: "local"},
	})
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) && d.Snapshot().Pending > 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if d.Snapshot().Pending != 0 {
		t.Fatalf("expected pending=0 after machine_up reconcile, got %+v", d.Snapshot())
	}
}

func TestDaemonRetryOnUncertainCodexAnswerError(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	var attempts int
	var mu sync.Mutex
	doneCh := make(chan struct{})

	d := NewDaemon(DaemonOptions{
		Config: Config{
			StateDir:            stateDir,
			PresentDelay:        5 * time.Millisecond,
			LaterDur:            time.Minute,
			AnswerRetryInterval: 20 * time.Millisecond,
			AnswerRetryLimit:    4,
		},
		Watch: func(ctx context.Context, _ func(core.WatchEvent)) { <-ctx.Done() },
		GetDecision: func(_ context.Context, _, id string) (api.Decision, error) {
			return *sampleDecision(id), nil
		},
		RunAnswer: func(_ context.Context, _ []string) core.CommandResult {
			mu.Lock()
			defer mu.Unlock()
			attempts++
			if attempts == 1 {
				return core.CommandResult{
					Code:   1,
					Stderr: `{"error":{"code":"screen_prompt_input_failed"}}`,
				}
			}
			close(doneCh)
			return core.CommandResult{Code: 0}
		},
		SpawnDialog: func(_ string, _ core.DialogSpec) (DialogHandle, error) {
			h := newFakeDialogHandle()
			go func() {
				h.emit(map[string]any{"result": "answer", "option_ids": []string{"yes"}})
				h.finish(nil)
			}()
			return h, nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := d.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer d.Stop()

	d.HandleWatchEvent(core.WatchEvent{
		Event:    "created",
		Machine:  core.Machine{ID: "mini", Label: "mini"},
		Decision: sampleDecision("d-retry"),
	})

	select {
	case <-doneCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for answer retry")
	}
	mu.Lock()
	got := attempts
	mu.Unlock()
	if got < 2 {
		t.Fatalf("expected >= 2 attempts, got %d", got)
	}
}

func TestNativeDialogHostMultiplexing(t *testing.T) {
	tmp := t.TempDir()
	driver := filepath.Join(tmp, "fake-host.sh")
	script := `#!/usr/bin/env python3
import sys, json
for raw in sys.stdin:
    raw = raw.strip()
    if not raw:
        continue
    msg = json.loads(raw)
    op = msg.get("op")
    if op == "open":
        k = msg["key"]
        print(json.dumps({"key": k, "event": "shown"}), flush=True)
        print(json.dumps({"key": k, "result": "answer", "option_ids": ["ok"]}), flush=True)
        print(json.dumps({"key": k, "event": "closed"}), flush=True)
    elif op == "stop":
        break
`
	if err := os.WriteFile(driver, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Parallel() // after the script is written; see TestNativeDialogHostRetiresIdleProcess

	host := NewNativeDialogHost(driver, tmp, nil)
	spec1 := filepath.Join(tmp, "w1.json")
	spec2 := filepath.Join(tmp, "w2.json")
	h1, err := host.Open(spec1)
	if err != nil {
		t.Fatal(err)
	}
	h2, err := host.Open(spec2)
	if err != nil {
		t.Fatal(err)
	}

	var got1, got2 []string
	for line := range h1.Lines() {
		got1 = append(got1, line)
	}
	<-h1.Exited()
	for line := range h2.Lines() {
		got2 = append(got2, line)
	}
	<-h2.Exited()
	host.Stop()

	if len(got1) != 2 || len(got2) != 2 {
		t.Fatalf("expected 2 lines per window, got w1=%v w2=%v", got1, got2)
	}
}

// An idle panel process quits, and the next decision opens in a new process
// running the binary Resolve names then (a panel installed meanwhile).
func TestNativeDialogHostRetiresIdleProcess(t *testing.T) {
	tmp := t.TempDir()
	starts := filepath.Join(tmp, "starts.log")
	fake := func(name string) string {
		path := filepath.Join(tmp, name)
		script := `#!/usr/bin/env python3
import sys, json
with open(` + "'" + starts + "'" + `, "a") as f:
    f.write("` + name + `\n")
for raw in sys.stdin:
    raw = raw.strip()
    if not raw:
        continue
    msg = json.loads(raw)
    op = msg.get("op")
    if op == "open":
        k = msg["key"]
        print(json.dumps({"key": k, "event": "shown", "by": "` + name + `"}), flush=True)
        print(json.dumps({"key": k, "event": "closed"}), flush=True)
    elif op == "stop":
        break
`
		if err := os.WriteFile(path, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// The scripts are written before t.Parallel: a parallel test forking
	// while a script is still open for writing makes exec fail with
	// "text file busy" on Linux.
	oldBin, newBin := fake("old"), fake("new")
	t.Parallel()
	host := NewNativeDialogHost(oldBin, tmp, nil)
	host.IdleRetire = 20 * time.Millisecond
	var mu sync.Mutex
	next := oldBin
	host.Resolve = func() (string, error) { mu.Lock(); defer mu.Unlock(); return next, nil }
	defer host.Stop()

	shownBy := func(spec string) string {
		t.Helper()
		h, err := host.Open(filepath.Join(tmp, spec))
		if err != nil {
			t.Fatal(err)
		}
		var by string
		for line := range h.Lines() {
			if strings.Contains(line, `"by"`) {
				by = line
			}
		}
		<-h.Exited()
		return by
	}
	if got := shownBy("w1.json"); !strings.Contains(got, `"old"`) {
		t.Fatalf("first decision shown by %q, want old", got)
	}
	mu.Lock()
	next = newBin
	mu.Unlock()
	deadline := time.Now().Add(3 * time.Second)
	for {
		host.mu.Lock()
		gone := host.cmd == nil
		host.mu.Unlock()
		if gone {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("idle panel process did not quit")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := shownBy("w2.json"); !strings.Contains(got, `"new"`) {
		t.Fatalf("decision after idle shown by %q, want new", got)
	}
	raw, err := os.ReadFile(starts)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "old\nnew\n" {
		t.Fatalf("panel processes started: %q, want old then new", raw)
	}
}

// A decision arriving while the idle panel is quitting waits for it and opens
// in a new process instead of being lost.
func TestNativeDialogHostOpenDuringRetire(t *testing.T) {
	tmp := t.TempDir()
	driver := filepath.Join(tmp, "slow-stop.sh")
	script := `#!/usr/bin/env python3
import sys, json, time
for raw in sys.stdin:
    raw = raw.strip()
    if not raw:
        continue
    msg = json.loads(raw)
    op = msg.get("op")
    if op == "open":
        k = msg["key"]
        print(json.dumps({"key": k, "event": "shown"}), flush=True)
        print(json.dumps({"key": k, "event": "closed"}), flush=True)
    elif op == "stop":
        time.sleep(0.2)
        break
`
	if err := os.WriteFile(driver, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Parallel() // after the script is written; see TestNativeDialogHostRetiresIdleProcess
	host := NewNativeDialogHost(driver, tmp, nil)
	host.IdleRetire = time.Millisecond
	defer host.Stop()
	for _, spec := range []string{"a.json", "b.json"} {
		h, err := host.Open(filepath.Join(tmp, spec))
		if err != nil {
			t.Fatal(err)
		}
		lines := 0
		for range h.Lines() {
			lines++
		}
		if exit := <-h.Exited(); exit.Err != nil || lines != 1 {
			t.Fatalf("%s: lines=%d exit=%+v", spec, lines, exit)
		}
		// Let the retire start before the next decision arrives.
		deadline := time.Now().Add(3 * time.Second)
		for {
			host.mu.Lock()
			r := host.retiring || host.cmd == nil
			host.mu.Unlock()
			if r || time.Now().After(deadline) {
				break
			}
			time.Sleep(time.Millisecond)
		}
	}
}

// An approval refused because this bridge is not one the server started asks
// for a replacement and leaves the panel without an error; without a
// replacement the panel shows the error and can answer again.
func TestDaemonUnregisteredBridgeAsksForReplacement(t *testing.T) {
	t.Parallel()
	refused := `{"error":{"code":"permission_denied","message":"command guard decisions require an authenticated client outside all panes"},"id":"cli:decision:answer"}`
	for _, replaced := range []bool{true, false} {
		t.Run(map[bool]string{true: "replaced", false: "not replaced"}[replaced], func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var reasons []string
			answered := make(chan struct{}, 1)
			handle := newFakeDialogHandle()
			d := NewDaemon(DaemonOptions{
				Config: Config{StateDir: t.TempDir(), PresentDelay: 5 * time.Millisecond, LaterDur: time.Minute},
				Watch:  func(ctx context.Context, _ func(core.WatchEvent)) { <-ctx.Done() },
				GetDecision: func(_ context.Context, _, id string) (api.Decision, error) {
					return *sampleDecision(id), nil
				},
				RunAnswer: func(_ context.Context, _ []string) core.CommandResult {
					defer func() { answered <- struct{}{} }()
					return core.CommandResult{Code: 1, Stdout: refused}
				},
				SpawnDialog: func(_ string, _ core.DialogSpec) (DialogHandle, error) {
					go handle.emit(map[string]any{"result": "answer", "option_ids": []string{"yes"}})
					return handle, nil
				},
				ReplaceUnregistered: func(reason string) bool {
					mu.Lock()
					defer mu.Unlock()
					reasons = append(reasons, reason)
					return replaced
				},
			})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if err := d.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer d.Stop()
			d.HandleWatchEvent(core.WatchEvent{Event: "created", Machine: core.Machine{ID: "local", Label: "local"}, Decision: sampleDecision("d-unregistered")})
			select {
			case <-answered:
			case <-time.After(2 * time.Second):
				t.Fatal("the answer was not sent")
			}
			errorShown := func() bool {
				handle.mu.Lock()
				defer handle.mu.Unlock()
				for _, r := range handle.responses {
					if r["status"] == "error" {
						return true
					}
				}
				return false
			}
			deadline := time.Now().Add(2 * time.Second)
			for {
				mu.Lock()
				asked := len(reasons)
				mu.Unlock()
				if asked == 1 && (replaced || errorShown()) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("replacement asked %d times, error shown %v", asked, errorShown())
				}
				time.Sleep(5 * time.Millisecond)
			}
			if replaced && errorShown() {
				t.Fatal("the panel showed an error while the bridge is being replaced")
			}
		})
	}
}

// A replacement is asked for at most once in selfRefreshQuiet, so a
// replacement that is itself unregistered does not loop.
func TestRequestReplacementOnceInQuietPeriod(t *testing.T) {
	tmp := t.TempDir()
	calls := filepath.Join(tmp, "calls")
	bin := filepath.Join(tmp, "ikesu")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho \"$@\" >> '"+calls+"'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Parallel() // after the script is written; see TestNativeDialogHostRetiresIdleProcess
	state := t.TempDir()
	if !requestReplacement(bin, state, "test", func(string) {}) {
		t.Fatal("first request was not made")
	}
	if requestReplacement(bin, state, "test", func(string) {}) {
		t.Fatal("second request within the quiet period was made")
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		raw, _ := os.ReadFile(calls)
		if string(raw) == "guard bridge-refresh\n" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("ikesu was run with %q, want one guard bridge-refresh", raw)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !unregisteredAnswerError(`{"error":{"code":"permission_denied","message":"command guard decisions require an authenticated client outside all panes"}}`) ||
		unregisteredAnswerError(`{"error":{"code":"permission_denied","message":"other"}}`) {
		t.Fatal("unregisteredAnswerError misjudged the refusal")
	}
}
