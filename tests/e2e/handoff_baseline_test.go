//go:build handoff_baseline

package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
)

// The upgrade procedure hands a running server from the released binary to
// the new one, and rolls back by handing it to the released binary again.
// This test requires a separately built released binary in
// HANDOFF_BASELINE_EXE (absolute path); it checks both directions keep the
// pane and its input.
func TestLiveHandoffFromAndToBaselineRelease(t *testing.T) {
	baseline := os.Getenv("HANDOFF_BASELINE_EXE")
	if baseline == "" || !filepath.IsAbs(baseline) {
		t.Fatal("HANDOFF_BASELINE_EXE must name the absolute released executable")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(home, ".ikesu-handoff-baseline-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	next := filepath.Join(dir, "ikesu")
	data, err := os.ReadFile(binPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(next, data, 0o700); err != nil {
		t.Fatal(err)
	}
	version := func(exe string) string {
		out, err := exec.Command(exe, "--version").Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimPrefix(strings.TrimSpace(string(out)), "ikesu ")
	}
	oldVersion, newVersion := version(baseline), version(next)
	if oldVersion == newVersion {
		t.Fatalf("baseline and new binary report the same version %s", oldVersion)
	}
	s := startVersionMode(t, nil, false, baseline, baseline)
	s.send("printf 'BASELINE_BEFORE_OK\\n'\r")
	s.waitFor("input on the released server", 15*time.Second, func(text string) bool { return strings.Contains(text, "BASELINE_BEFORE_OK") })
	serverVersion := func() string {
		var pong api.PongResult
		s.rpc(api.MethodPing, api.EmptyParams{}, &pong)
		return pong.Version
	}
	if got := serverVersion(); got != oldVersion {
		t.Fatalf("server version %s, want released %s", got, oldVersion)
	}

	// Upgrade: released server → new binary.
	upgrade := exec.Command(next, "--session", s.name, "server", "live-handoff", "--import-exe", next)
	upgrade.Env = append(os.Environ(), "IKESU_STATE_DIR="+s.stateDir)
	if out, err := upgrade.CombinedOutput(); err != nil {
		t.Fatalf("upgrade handoff: %v %s", err, out)
	}
	if got := serverVersion(); got != newVersion {
		t.Fatalf("server version after upgrade %s, want %s", got, newVersion)
	}
	s.send("printf 'AFTER_UPGRADE_OK\\n'\r")
	s.waitFor("input after the upgrade", 15*time.Second, func(text string) bool { return strings.Contains(text, "AFTER_UPGRADE_OK") })

	// Rollback: new server → released binary, requested with the released CLI.
	rollback := exec.Command(baseline, "--session", s.name, "server", "live-handoff", "--import-exe", baseline)
	rollback.Env = append(os.Environ(), "IKESU_STATE_DIR="+s.stateDir)
	if out, err := rollback.CombinedOutput(); err != nil {
		t.Fatalf("rollback handoff: %v %s", err, out)
	}
	if got := serverVersion(); got != oldVersion {
		t.Fatalf("server version after rollback %s, want %s", got, oldVersion)
	}
	s.send("printf 'AFTER_ROLLBACK_OK\\n'\r")
	s.waitFor("input after the rollback", 15*time.Second, func(text string) bool { return strings.Contains(text, "AFTER_ROLLBACK_OK") })
}
