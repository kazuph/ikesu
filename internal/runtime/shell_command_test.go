package runtime

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/platform"
	"golang.org/x/term"
)

// lineEditorShellEnv makes the test binary act as an interactive shell (see
// TestMain). Its value picks the behaviour:
//
//	editor     startup files run in canonical mode for a moment, then the
//	           shell drops type-ahead and reads one line with a line editor
//	canonical  the shell has no line editor and reads one line in canonical mode
//	exit       the shell exits during startup
const lineEditorShellEnv = "IKESU_TEST_LINE_EDITOR_SHELL"

// lineEditorShellStartup is how long the shell's startup files run.
const lineEditorShellStartup = 300 * time.Millisecond

func runLineEditorShell() int {
	mode := os.Getenv(lineEditorShellEnv)
	fmt.Print("SHELL_LOADING\r\n")
	time.Sleep(lineEditorShellStartup)
	var line string
	switch mode {
	case "exit":
		return 3
	case "canonical":
		fmt.Print("shell$ ")
		read, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		line = strings.TrimRight(read, "\r\n")
	default:
		// A shell may reset the terminal with TCSAFLUSH as its line editor
		// starts; whatever was typed during startup is lost.
		if err := platform.FlushInput(0); err != nil {
			fmt.Printf("SHELL_FLUSH_FAILED:%v\r\n", err)
			return 1
		}
		state, err := term.MakeRaw(0)
		if err != nil {
			fmt.Printf("SHELL_RAW_FAILED:%v\r\n", err)
			return 1
		}
		fmt.Print("shell$ ")
		var b [1]byte
		for {
			if n, err := os.Stdin.Read(b[:]); err != nil || n == 0 {
				_ = term.Restore(0, state)
				return 1
			}
			if b[0] == '\r' || b[0] == '\n' {
				break
			}
			line += string(b[:])
		}
		_ = term.Restore(0, state)
	}
	fmt.Printf("\r\nSHELL_RAN:[%s]\r\n", line)
	// Stay alive like a shell at its next prompt.
	_, _ = bufio.NewReader(os.Stdin).ReadString(0)
	return 0
}

func spawnLineEditorShell(t *testing.T, mode string) (*Supervisor, *Pane) {
	t.Helper()
	s := NewSupervisor()
	t.Cleanup(s.KillAll)
	s.SetShell(os.Args[0], "non_login")
	p, err := s.SpawnWith(1, t.TempDir(), 80, 12, []string{lineEditorShellEnv + "=" + mode}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s, p
}

func TestTypeShellCommandWaitsForTheLineEditor(t *testing.T) {
	t.Parallel()
	_, p := spawnLineEditorShell(t, "editor")
	// Input written as the shell starts is what the shell drops: the line
	// must still arrive whole, so TypeShellCommand cannot have written early.
	if _, err := p.WriteToPTY([]byte("EARLY")); err != nil {
		t.Fatal(err)
	}
	line := ShellCommandLine([]string{"agy", "--model", "it's two words"})
	if err := p.TypeShellCommand(context.Background(), p.ManualInputSequence(), line); err != nil {
		t.Fatal(err)
	}
	lines := waitReadMarker(t, p, "SHELL_RAN:")
	want := "SHELL_RAN:[agy --model 'it'\\''s two words']"
	if !strings.Contains(strings.Join(lines, "\n"), want) {
		t.Fatalf("shell did not read the command line as typed: %q", lines)
	}
}

func TestTypeShellCommandFailsWhenTheShellExits(t *testing.T) {
	t.Parallel()
	_, p := spawnLineEditorShell(t, "exit")
	err := p.TypeShellCommand(context.Background(), p.ManualInputSequence(), "agy")
	if err == nil || !strings.Contains(err.Error(), "exited") {
		t.Fatalf("want an exit error, got %v", err)
	}
}

func TestTypeShellCommandFailsOnCanceledContext(t *testing.T) {
	t.Parallel()
	_, p := spawnLineEditorShell(t, "editor")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := p.TypeShellCommand(ctx, p.ManualInputSequence(), "agy"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want the context error, got %v", err)
	}
	// Nothing was typed: the shell still waits for its line after startup.
	waitReadMarker(t, p, "shell$")
	if lines, _ := p.ReadLines("recent_unwrapped", true); strings.Contains(strings.Join(lines, "\n"), "SHELL_RAN") {
		t.Fatalf("command typed after cancel: %q", lines)
	}
}

// Keys the user typed into the pane after it opened win: the command is not
// appended to their input.
func TestTypeShellCommandYieldsToTheUsersTyping(t *testing.T) {
	t.Parallel()
	_, p := spawnLineEditorShell(t, "editor")
	sequence := p.ManualInputSequence()
	p.RecordKeyInput()
	if err := p.TypeShellCommand(context.Background(), sequence, "agy"); err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("want an interrupted submission, got %v", err)
	}
	waitReadMarker(t, p, "shell$")
	if lines, _ := p.ReadLines("recent_unwrapped", true); strings.Contains(strings.Join(lines, "\n"), "SHELL_RAN") {
		t.Fatalf("command typed over the user's input: %q", lines)
	}
}

// A shell without a line editor never leaves canonical mode; at the limit the
// line is typed, and the kernel keeps it queued for the shell's read.
func TestTypeShellCommandTypesIntoCanonicalShellAtTheLimit(t *testing.T) {
	previous := ShellCommandReadyLimit
	ShellCommandReadyLimit = lineEditorShellStartup / 2
	t.Cleanup(func() { ShellCommandReadyLimit = previous })
	_, p := spawnLineEditorShell(t, "canonical")
	if err := p.TypeShellCommand(context.Background(), p.ManualInputSequence(), "agy"); err != nil {
		t.Fatal(err)
	}
	waitReadMarker(t, p, "SHELL_RAN:[agy]")
}

func TestTypeShellCommandRejectsMultipleLines(t *testing.T) {
	t.Parallel()
	var p Pane
	for _, line := range []string{"agy\nrm -rf x", "agy '\x15rm -rf x'", "agy '\x1b[A'", "agy '\x7f'"} {
		if err := p.TypeShellCommand(context.Background(), p.ManualInputSequence(), line); err == nil {
			t.Fatalf("a control character in %q was accepted", line)
		}
	}
}

func TestShellCommandLineQuotesOnlyWhatNeedsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		argv []string
		want string
	}{
		{[]string{"agy"}, "agy"},
		{[]string{"agy", "--model=gemini-3.5", "./dir", "a@b:c,d%e+f"}, "agy --model=gemini-3.5 ./dir a@b:c,d%e+f"},
		{[]string{"agy", ""}, "agy ''"},
		{[]string{"agy", "two words", "$HOME", "~", "a;b", "*"}, "agy 'two words' '$HOME' '~' 'a;b' '*'"},
		{[]string{"agy", "it's"}, `agy 'it'\''s'`},
		{[]string{"/opt/agy bin/agy"}, "'/opt/agy bin/agy'"},
		{[]string{"agy", "=ls", "%1", "a=b"}, "agy '=ls' '%1' a=b"},
	} {
		if got := ShellCommandLine(tc.argv); got != tc.want {
			t.Errorf("ShellCommandLine(%q) = %q, want %q", tc.argv, got, tc.want)
		}
	}
}
