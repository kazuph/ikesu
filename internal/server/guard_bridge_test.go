package server

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/kazuph/ikesu/internal/plugin"
)

func TestOfficialGuardBridgeLaunchers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ id, dir, kind string }{
		{"kazuph.android", "android/bridge", "android"},
		{"kazuph.mac-dialog-decisions", "mac-dialog-decisions", "mac-dialog"},
		{"kazuph.slack-decisions", "slack-decisions", "slack"},
	} {
		p := plugin.Installed{Manifest: plugin.Manifest{ID: tc.id}, Root: filepath.Join("../../apps", tc.dir)}
		if got := officialBridge(p, []string{"./ensure-daemon"}); got != tc.kind {
			t.Errorf("%s launcher recognized as %q", tc.id, got)
		}
		body, err := os.ReadFile(filepath.Join(p.Root, "ensure-daemon"))
		if err != nil {
			t.Fatal(err)
		}
		p.Root = t.TempDir()
		if err := os.WriteFile(filepath.Join(p.Root, "ensure-daemon"), append([]byte("#!/bin/sh\nexit 0\n"), body...), 0700); err != nil {
			t.Fatal(err)
		}
		if got := officialBridge(p, []string{"./ensure-daemon"}); got != "" {
			t.Errorf("modified %s wrapper was trusted", tc.id)
		}
	}
}
