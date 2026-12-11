package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/bridge/core"
	"github.com/kazuph/ikesu/internal/guard"
	"github.com/kazuph/ikesu/internal/monitor"
	"github.com/kazuph/ikesu/internal/platform"
)

type runningBridge struct {
	PluginDir string
	Info      core.DaemonInfo
}

func findOutdatedGoBridges(home, targetVersion string, warnings io.Writer) []runningBridge {
	pluginsRoot := filepath.Join(home, ".local", "state", "ikesu", "plugins")
	entries, err := os.ReadDir(pluginsRoot)
	if err != nil {
		return nil
	}
	var out []runningBridge
	for _, entry := range entries {
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		stateDir := filepath.Join(pluginsRoot, entry.Name())
		info, alive := core.OwnerAlive(stateDir)
		if !alive || info.Bridge == "" || info.Version == targetVersion {
			continue
		}
		out = append(out, runningBridge{
			PluginDir: stateDir,
			Info:      info,
		})
	}
	_ = warnings
	return out
}

func (r *runner) bridgeUpgradeRequest(method string, params any) (json.RawMessage, error) {
	raw, err := r.request("cli:guard:bridge-upgrade", method, params)
	if err != nil {
		return nil, err
	}
	var response api.Response
	if err := json.Unmarshal(raw, &response); err != nil {
		return nil, err
	}
	if response.Err != nil {
		return nil, response.Err
	}
	return response.Result, nil
}

func (r *runner) bridgeRegistered(pid int) (bool, error) {
	raw, err := r.bridgeUpgradeRequest(api.MethodGuardBridgeStatus, api.GuardBridgeStatusParams{PID: pid})
	if err != nil {
		return false, err
	}
	var result api.GuardBridgeStatusResult
	err = json.Unmarshal(raw, &result)
	return result.Registered, err
}

func (r *runner) restartUpgradedBridges(targetVersion string, out io.Writer) error {
	root := filepath.Join(api.StateDir(), "plugins")
	var failures []error
	for _, item := range []struct{ id, kind string }{
		{"kazuph.android", "android"}, {"kazuph.slack-decisions", "slack"}, {"kazuph.mac-dialog-decisions", "mac-dialog"},
	} {
		dir := filepath.Join(root, item.id)
		info, alive := core.OwnerAlive(dir)
		if !alive {
			// A refresh that stopped this bridge and then failed to start the new
			// one leaves the marker; start it now rather than treat it as off.
			if _, err := os.Stat(filepath.Join(dir, bridgeRestartMarker)); err == nil {
				if err := r.startUpgradedBridge(dir, item.kind, "stopped", item.id, targetVersion, out); err != nil {
					failures = append(failures, fmt.Errorf("%s bridge: %w", item.kind, err))
				}
			}
			continue
		}
		if info.Bridge != item.kind {
			continue
		}
		if err := r.restartUpgradedBridge(dir, info, item.id, targetVersion, out); err != nil {
			failures = append(failures, fmt.Errorf("%s bridge: %w", item.kind, err))
		}
	}
	return errors.Join(failures...)
}

func (r *runner) restartUpgradedBridge(dir string, info core.DaemonInfo, pluginID, version string, out io.Writer) error {
	registered, err := r.bridgeRegistered(info.PID)
	if err != nil {
		return err
	}
	if registered && info.Version == version {
		fmt.Fprintf(out, "bridge %s: registered (%d)\n", info.Bridge, info.PID)
		return nil
	}
	params := api.GuardBridgeEnsureParams{PluginID: pluginID, CheckOnly: true}
	if _, err := r.bridgeUpgradeRequest(api.MethodGuardBridgeEnsure, params); err != nil {
		return err
	}
	// The marker survives until the new bridge registers, so a retry after a
	// failed start brings the bridge back instead of skipping a stopped one.
	if err := os.WriteFile(filepath.Join(dir, bridgeRestartMarker), []byte(info.Version+"\n"), 0o600); err != nil {
		return err
	}
	if err := stopBridgeForUpgrade(dir, info); err != nil {
		return err
	}
	return r.startUpgradedBridge(dir, info.Bridge, info.Version, pluginID, version, out)
}

// bridgeRestartMarker marks a bridge that bridge-refresh stopped and has not
// yet seen registered under the new version.
const bridgeRestartMarker = "upgrade-restart"

func (r *runner) startUpgradedBridge(dir, kind, oldVersion, pluginID, version string, out io.Writer) error {
	_ = os.Remove(filepath.Join(dir, "starting.json"))
	params := api.GuardBridgeEnsureParams{PluginID: pluginID}
	if _, err := r.bridgeUpgradeRequest(api.MethodGuardBridgeEnsure, params); err != nil {
		return err
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if next, alive := core.OwnerAlive(dir); alive && next.Bridge == kind && next.Version == version {
			if ok, err := r.bridgeRegistered(next.PID); err != nil {
				return err
			} else if ok {
				_ = os.Remove(filepath.Join(dir, bridgeRestartMarker))
				fmt.Fprintf(out, "bridge %s: %s -> %s, registered (%d)\n", kind, oldVersion, version, next.PID)
				return nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("new bridge did not register")
}

func stopBridgeForUpgrade(dir string, info core.DaemonInfo) error {
	_, start, err := guard.ApprovalProcess(info.PID)
	if err != nil || start == "" {
		return fmt.Errorf("daemon process identity unavailable")
	}
	exe, err := monitor.Executable(info.PID)
	argv := platform.ProcArgs(info.PID)
	if err != nil || info.Executable == "" || !sameExecutablePath(exe, info.Executable) ||
		len(argv) != 4 || argv[1] != "bridge" || argv[2] != info.Bridge || argv[3] != "run" {
		return fmt.Errorf("daemon executable or arguments changed")
	}
	current, alive := core.OwnerAlive(dir)
	if !alive || current != info {
		return fmt.Errorf("daemon owner changed")
	}
	if _, again, err := guard.ApprovalProcess(info.PID); err != nil || again != start {
		return fmt.Errorf("daemon process changed")
	}
	if err := syscall.Kill(info.PID, syscall.SIGTERM); err != nil && err != syscall.ESRCH {
		return err
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !core.LockHeld(dir) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("daemon did not stop")
}

func sameExecutablePath(actual, recorded string) bool {
	if actual == recorded {
		return true
	}
	norm := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil && r != "" {
			return r
		}
		return filepath.Clean(p)
	}
	return norm(actual) == norm(recorded)
}
