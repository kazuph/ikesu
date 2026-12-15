package config

import (
	"os"
	"path/filepath"
	"syscall"
)

// withSaveLock serializes read-modify-write of the config file across
// processes (several clients can save settings at once). It locks the
// directory that holds the real file (after resolving a symlink), so links
// to the same file share one lock and no lock file is left beside a config
// kept in a dotfiles repository. Readers do not take the lock: the write is
// an atomic rename, so they see either the old or the new file.
func withSaveLock(path string, fn func() error) error {
	target, err := resolveWritePath(path)
	if err != nil {
		return err
	}
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := syscall.Flock(int(d.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(d.Fd()), syscall.LOCK_UN)
	return fn()
}
