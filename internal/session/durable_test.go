package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// BUG-5: a file that cannot be used is renamed to a timestamped backup with
// its bytes intact, and a second backup in the same second never replaces
// the first.
func TestMoveAsideKeepsEveryUnusableFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, SessionFileName)
	now := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	var backups []string
	for _, body := range []string{`{"version":2}`, `{nope`} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		backup, err := MoveAside(path, now)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(backup); err != nil || string(got) != body {
			t.Fatalf("backup %s = %q, %v; want %q", backup, got, err, body)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("original still at %s: %v", path, err)
		}
		backups = append(backups, backup)
	}
	if backups[0] != path+".corrupt-2026-12-14T08:00:00Z" || backups[0] == backups[1] {
		t.Fatalf("backups = %v", backups)
	}
}

// Atomic writes leave only the target, with the requested mode.
func TestWriteFileAtomicLeavesOnlyTheTarget(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "closed_spaces.json")
	for _, body := range []string{"one", "two"} {
		if err := WriteFileAtomic(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries = %v, %v", entries, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, %v", info, err)
	}
	if got, _ := os.ReadFile(path); string(got) != "two" {
		t.Fatalf("content = %q", got)
	}
	if err := SaveHistory(dir, History{Version: CurrentVersion}); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Fatalf("history left temp files: %v", entries)
	}
}
