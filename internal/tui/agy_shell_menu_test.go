package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/config"
	"github.com/kazuph/ikesu/internal/runtime"
	"github.com/kazuph/ikesu/internal/teststate"
)

// "New agy agent" opens the user's shell and types agy into it, so shell
// aliases for agy apply and the shell stays after agy exits.
func TestNewAgyAgentTypesAgyIntoTheUsersShell(t *testing.T) {
	teststate.Lock(t)
	a := specRuntimeApp(t)
	shell, _ := teststate.TypingShell(t, "0.2")
	teststate.Setenv(t, "SHELL", shell)
	if err := a.sup.WaitLoginPath(); err != nil {
		t.Fatal(err)
	}
	if err := a.StartInitialPane(); err != nil {
		t.Fatal(err)
	}
	var cfg config.Config
	cfg.AgentStart.Commands = map[string][]string{"agy": {"agy", "--model", "two words"}}
	a.SetSidebarConfig(cfg, false)
	a.openPaneMenu(50, 5, 1)
	a.activateMenu(menuIndex(a, "New agy agent"))
	pid := a.focusedPane()
	p := a.sup.Get(pid)
	if pid == 1 || p == nil {
		t.Fatal("agy pane not created", pid)
	}
	if argv := p.SpawnArgv(); argv != nil {
		t.Fatal("agy ran as the pane's process instead of the shell", argv)
	}
	waitUnwrappedText(t, p, "TYPING_SHELL_READ:[agy --model 'two words']")
	waitUnwrappedText(t, p, "AGY_RAN:[--model two words]")
	waitUnwrappedText(t, p, "AGY_EXITED")
	waitUnwrappedText(t, p, "TYPING_SHELL_BACK")
	if p.Snapshot().Dead {
		t.Fatal("the shell did not stay after agy exited")
	}
	// No lasting agy report: detection names the pane while agy runs only.
	if agent, _, ok := a.Reported(pid); ok {
		t.Fatal("pane reported as", agent)
	}
}

// A shell that exits before agy can be typed fails the start like an agent
// that could not start: the pane is closed and the error is shown.
func TestNewAgyAgentReportsAShellThatCannotTakeTheCommand(t *testing.T) {
	teststate.Lock(t)
	a := specRuntimeApp(t)
	shell, _ := teststate.TypingShell(t, "0")
	teststate.Setenv(t, "SHELL", shell)
	if err := a.sup.WaitLoginPath(); err != nil {
		t.Fatal(err)
	}
	if err := a.StartInitialPane(); err != nil {
		t.Fatal(err)
	}
	exiting := filepath.Join(teststate.TempDir(t), "exiting-shell")
	if err := os.WriteFile(exiting, []byte("#!/bin/sh\nexit 3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	teststate.Setenv(t, "SHELL", exiting)
	done := make(chan struct{})
	go func() { a.Run(); close(done) }()
	defer func() { a.Stop(); <-done; a.sup.KillAll() }()
	var pid int
	a.Do(func() {
		a.openPaneMenu(50, 5, 1)
		a.activateMenu(menuIndex(a, "New agy agent"))
		pid = a.focusedPane()
	})
	if pid == 1 {
		t.Fatal("agy pane not created")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var detail string
		var open bool
		a.Do(func() {
			if a.dialog != nil {
				detail = a.dialog.d.Detail
			}
			open = a.sup.Get(pid) != nil
		})
		if strings.Contains(detail, "agent agy could not start in the shell") {
			if open {
				t.Fatal("the failed agy pane stayed open")
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no start failure shown: %q", detail)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitUnwrappedText waits for text in the pane's output with soft-wrapped
// rows joined, since the split pane is narrower than the lines.
func waitUnwrappedText(t *testing.T, p *runtime.Pane, text string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		lines, err := p.ReadLines("recent_unwrapped", true)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.Join(lines, "\n"), text) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("pane did not show %s: %q", text, lines)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
