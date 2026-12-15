package plugin

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const isolationHooks = `[[actions]]
id="open"
title="Open"
command=["/usr/bin/true"]
[[link_handlers]]
id="open"
title="Open"
pattern="^https://example[.]test/"
action="open"
[[events]]
on="worktree.created"
command=["/usr/bin/true"]
`

// twoPlugins registers a.bad before b.good so the broken one is visited first.
func twoPlugins(t *testing.T) (*Engine, Installed, Installed) {
	t.Helper()
	root := t.TempDir()
	s := &Store{ConfigRoot: filepath.Join(root, "config"), StateRoot: filepath.Join(root, "state"), Version: "0.1.0"}
	manifest := func(id string) string {
		return strings.ReplaceAll(minimal, "example.local", id) + isolationHooks
	}
	bad, err := s.Link(writeManifest(t, manifest("a.bad")), true, nil)
	if err != nil {
		t.Fatal(err)
	}
	good, err := s.Link(writeManifest(t, manifest("b.good")), true, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &Engine{Store: s, SocketPath: filepath.Join(root, "socket"), BinPath: "/test/ikesu"}, bad, good
}

func logCount(t *testing.T, e *Engine, id string) int {
	t.Helper()
	e.Wait()
	logs, err := e.Store.Logs(id, nil)
	if err != nil {
		t.Fatal(err)
	}
	return len(logs)
}

// Regression for BUG-3: one plugin's broken manifest must not stop link
// handling or event hooks of other healthy plugins.
func TestBrokenManifestDoesNotBlockOtherPlugins(t *testing.T) {
	t.Parallel()
	e, bad, good := twoPlugins(t)
	if err := os.WriteFile(bad.ManifestPath, []byte("id = [broken"), 0600); err != nil {
		t.Fatal(err)
	}
	found, err := e.InvokeLink("https://example.test/a", Context{})
	if !found {
		t.Fatalf("healthy link handler did not run: %v", err)
	}
	if err == nil || !strings.Contains(err.Error(), "a.bad") {
		t.Fatalf("broken plugin error was not reported: %v", err)
	}
	if n := logCount(t, e, good.ID); n != 1 {
		t.Fatalf("healthy plugin link runs = %d, want 1", n)
	}
	err = e.Event("worktree.created", json.RawMessage(`{}`), Context{})
	if err == nil || !strings.Contains(err.Error(), "a.bad") {
		t.Fatalf("broken plugin error was not reported: %v", err)
	}
	if n := logCount(t, e, good.ID); n != 2 {
		t.Fatalf("healthy plugin runs after event = %d, want 2", n)
	}
}

// Regression for BUG-3: a hook start failure in one plugin must not skip the
// hooks of the plugins after it.
func TestEventInstalledStartFailureDoesNotBlockOtherPlugins(t *testing.T) {
	t.Parallel()
	e, bad, good := twoPlugins(t)
	startErr := errors.New("start refused")
	e.StartCommand = func(p Installed, _ []string, cmd *exec.Cmd) error {
		if p.ID == bad.ID {
			return startErr
		}
		return cmd.Start()
	}
	items, err := e.Store.List("")
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range []func() error{
		func() error { return e.EventInstalled(items, "worktree.created", json.RawMessage(`{}`), Context{}) },
		func() error { return e.Event("worktree.created", json.RawMessage(`{}`), Context{}) },
	} {
		if err := run(); !errors.Is(err, startErr) {
			t.Fatalf("start failure was not reported: %v", err)
		}
	}
	if n := logCount(t, e, good.ID); n != 2 {
		t.Fatalf("healthy plugin runs = %d, want 2", n)
	}
}
