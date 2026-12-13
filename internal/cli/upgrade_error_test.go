package cli

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpgradePingPreservesExitError(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "ping")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf 'probe failed'\nexit 7\n"), 0700); err != nil {
		t.Fatal(err)
	}
	version, err := upgradePing(binary, "test")
	var exit *exec.ExitError
	if version != "" || !errors.As(err, &exit) || exit.ExitCode() != 7 || !strings.Contains(err.Error(), "probe failed") {
		t.Fatalf("upgradePing = (%q, %v), want wrapped exit code 7 and probe output", version, err)
	}
}

func TestUpgradePingRejectsMalformedSuccess(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "ping")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf 'no version'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	version, err := upgradePing(binary, "test")
	if version != "" || err == nil || err.Error() != "server ping failed for test: <nil> no version" {
		t.Fatalf("unexpected upgradePing result: (%q, %v)", version, err)
	}
}
