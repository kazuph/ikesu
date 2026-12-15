package config

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Regression for C1/C2: the config file was read without any size limit (a
// 32 MiB file took seconds to parse). Every reader must refuse an oversized
// file with a clear error, and a save must not rewrite it.
func TestOversizedConfigFileIsRejected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	big := append([]byte("onboarding = false\n# "), bytes.Repeat([]byte("x"), MaxConfigFileBytes)...)
	if err := os.WriteFile(path, big, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvVar, path)
	check := func(name string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("%s accepted an oversized config: %v", name, err)
		}
	}
	_, err := Load()
	check("Load", err)
	_, err = LoadReloaded(Config{})
	check("LoadReloaded", err)
	check("SaveOnboarding", SaveOnboarding(true))
	_, err = PlanMigrate(path)
	check("PlanMigrate", err)
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, big) {
		t.Fatalf("oversized config was rewritten: %v", err)
	}
	// A normal config right below the limit is still read.
	small := []byte("onboarding = false\n# " + strings.Repeat("x", 1024) + "\n")
	if err := os.WriteFile(path, small, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
}
