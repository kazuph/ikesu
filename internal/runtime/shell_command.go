package runtime

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/kazuph/ikesu/internal/platform"
)

// ShellCommandReadyLimit bounds the wait for a pane's shell to read a
// command. A shell with a line editor (zsh, bash, fish) takes the terminal
// out of canonical mode at its first prompt, well before the limit. A shell
// without one (dash) never does; at the limit the line is typed while that
// shell still leads the terminal, because the kernel keeps canonical
// type-ahead queued for it.
var ShellCommandReadyLimit = 15 * time.Second

// shellReadyPoll is how often the terminal state is checked while waiting.
// The checks are two ioctls on the pane's own PTY.
const shellReadyPoll = 10 * time.Millisecond

// AgentTypedIntoShell reports whether an agent launch opens the pane with the
// user's interactive shell and types the command into it, instead of running
// the command as the pane's process. agy is launched this way: shell aliases
// for it (agy='agy --dangerously-skip-permissions') apply, and the shell
// stays in the pane after agy exits. agent is the menu's agent key ("" when
// unknown); argv is the command.
func AgentTypedIntoShell(agent string, argv []string) bool {
	return agent == "agy" || len(argv) > 0 && filepath.Base(argv[0]) == "agy"
}

// ShellCommandLine joins argv into one command line that a POSIX shell or
// fish reads back as the same words. Words made only of characters that need
// no quoting stay bare, so a shell alias on the first word still applies.
func ShellCommandLine(argv []string) string {
	words := make([]string, len(argv))
	for i, arg := range argv {
		words[i] = shellQuote(arg)
	}
	return strings.Join(words, " ")
}

func shellQuote(arg string) string {
	if arg == "" {
		return "''"
	}
	bare := true
	for _, r := range arg {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_@%+=:,./-", r)) {
			bare = false
			break
		}
	}
	// zsh expands a leading = to a command path (EQUALS) and a leading %
	// names a job, so such a word is quoted too.
	if bare && !strings.HasPrefix(arg, "=") && !strings.HasPrefix(arg, "%") {
		return arg
	}
	return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
}

// TypeShellCommand types line and Enter into the pane's interactive shell
// once the shell reads a command: the shell leads the terminal's foreground
// process group and its line editor has taken the terminal out of canonical
// mode. Nothing is written earlier, since a shell may discard or garble
// type-ahead while its startup files run. It fails when the pane exits, ctx
// ends, another program holds the terminal at ShellCommandReadyLimit, or
// someone typed into the pane after ManualInputSequence returned sequence
// (take it when the pane opens).
func (p *Pane) TypeShellCommand(ctx context.Context, sequence uint64, line string) error {
	// The line editor acts on control characters (Ctrl-U kills the line,
	// ESC starts a key sequence) instead of inserting them, so a command
	// carrying one would not run as written.
	if strings.ContainsFunc(line, unicode.IsControl) {
		return errors.New("shell command line must be one line without control characters")
	}
	limit := time.NewTimer(ShellCommandReadyLimit)
	defer limit.Stop()
	tick := time.NewTicker(shellReadyPoll)
	defer tick.Stop()
	expired := false
	for {
		leads, editing := p.shellTerminalState()
		if leads && (editing || expired) {
			break
		}
		if expired {
			return fmt.Errorf("shell did not become ready for input within %s", ShellCommandReadyLimit)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-p.done:
			return errors.New("shell exited before the command was typed")
		case <-limit.C:
			expired = true
		case <-tick.C:
		}
	}
	_, err := p.WritePTYIfInputUnchanged(sequence, []byte(line+"\r"), nil)
	return err
}

// shellTerminalState reports whether the pane's shell leads the foreground
// process group of its terminal and whether that terminal is out of
// canonical mode.
func (p *Pane) shellTerminalState() (leads, editing bool) {
	shell := p.ShellPID()
	f := p.currentPTY()
	if shell <= 0 || f == nil {
		return false, false
	}
	raw, err := f.SyscallConn()
	if err != nil {
		return false, false
	}
	// Control keeps the descriptor open while the ioctls run.
	_ = raw.Control(func(fd uintptr) {
		leads = platform.ForegroundPID(int(fd)) == shell
		editing = leads && platform.LineEditing(int(fd))
	})
	return leads, editing
}
