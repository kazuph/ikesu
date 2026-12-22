package machine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/childenv"
	"github.com/kazuph/ikesu/internal/config"
)

// Recover is only run on explicit request. Ordinary SSH probes, retries and
// catalog reloads must never start a remote server.
func (c Catalog) Recover(parent context.Context, p Profile, binary string) error {
	if err := c.EnsureRemoteServer(parent, p, binary); err != nil {
		return err
	}
	_, err := c.Change(p.ID, "enable", "", &p)
	return err
}

// EnsureRemoteServer checks whether the remote session server is running and,
// if it reports server_not_running, starts it and waits for a pong response.
// Unlike Recover, it does not rewrite the machine catalog.
func (c Catalog) EnsureRemoteServer(parent context.Context, p Profile, binary string) error {
	if err := ValidateAdd(nil, p.Target, p.Label, p.Session); err != nil {
		return err
	}
	check := func() error {
		saved, err := c.Read()
		if err != nil {
			return err
		}
		current, err := Resolve(saved, p.ID, false)
		if err != nil {
			return err
		}
		if current.Target != p.Target || current.Session != p.Session {
			return fmt.Errorf("saved machine changed; reopen the machine list")
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	managed, err := PrepareSSH(cfg, p.Target)
	if err != nil {
		return err
	}
	defer managed.Close()
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	if binary == "" {
		binary = "ikesu"
	}
	run := func(args []string) ([]byte, error) {
		cmd := childenv.CommandContext(ctx, "ssh", managed.Args(args)...)
		cmd.WaitDelay = time.Second
		return cmd.CombinedOutput()
	}
	started := false
	for {
		output, err := run(ForwardArgs(p, binary, []string{"server", "ping"}))
		if ctx.Err() != nil {
			return fmt.Errorf("%s: %w (check power, login, Tailscale and SSH)", p.Target, ctx.Err())
		}
		var resp api.Response
		var pong struct{ Type string }
		valid := json.Unmarshal(output, &resp) == nil && resp.ID == "cli:ping"
		if err == nil && valid && resp.Err == nil && json.Unmarshal(resp.Result, &pong) == nil && pong.Type == "pong" {
			return check()
		}
		var exit *exec.ExitError
		if !valid || resp.Err == nil || resp.Err.Code != api.ErrServerNotRunning || !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return fmt.Errorf("%s: check power, login, Tailscale and SSH. %s", p.Target, strings.TrimSpace(string(output)))
		}
		if !started {
			if err := check(); err != nil {
				return err
			}
			// Use the same explicit binary and session as ForwardArgs, including
			// on older hosts. The server itself owns the exclusive lifetime lock.
			bin := Quote(binary)
			if binary == "ikesu" {
				bin = `"$HOME/.local/bin/ikesu"`
			}
			script := `umask 077; nohup ` + bin + ` --session ` + Quote(p.Session) + ` server </dev/null >/dev/null 2>&1 &`
			out, err := run(append(sshTarget(p.Target), remoteScript(script)))
			if err != nil {
				return fmt.Errorf("start %s: %w: %s", p.Target, err, strings.TrimSpace(string(out)))
			}
			started = true
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: server did not respond: %w", p.Target, ctx.Err())
		case <-time.After(250 * time.Millisecond):
		}
	}
}
