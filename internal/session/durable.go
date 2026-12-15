package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// WriteFileAtomic replaces path with data so a crash leaves either the old
// or the new contents: a unique temp file in the same directory is written
// and fsynced, renamed over path, and the directory is fsynced so the
// rename itself survives a power loss.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	w, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := w.Name()
	fail := func(err error) error {
		w.Close()
		os.Remove(tmp)
		return err
	}
	if err := w.Chmod(perm); err != nil {
		return fail(err)
	}
	if _, err := w.Write(data); err != nil {
		return fail(err)
	}
	if err := w.Sync(); err != nil {
		return fail(err)
	}
	if err := w.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return syncDir(dir)
}

// syncDir fsyncs a directory so a rename or create in it is durable.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// MoveAside renames a file that could not be used (unreadable, damaged or
// another version) to "<path>.corrupt-<RFC3339 UTC>" so a later save never
// overwrites it, and returns the new path. An existing backup is never
// replaced: a numeric suffix is added instead.
func MoveAside(path string, now time.Time) (string, error) {
	base := path + ".corrupt-" + now.UTC().Format(time.RFC3339)
	target := base
	for i := 1; ; i++ {
		if _, err := os.Lstat(target); errors.Is(err, os.ErrNotExist) {
			break
		} else if err != nil {
			return "", err
		}
		if i > 1000 {
			return "", fmt.Errorf("no free backup name for %s", path)
		}
		target = fmt.Sprintf("%s-%d", base, i)
	}
	// A hard link never replaces an existing name, unlike rename, so a
	// backup that appeared meanwhile is not clobbered.
	if err := os.Link(path, target); err != nil {
		return "", err
	}
	if err := os.Remove(path); err != nil {
		return "", err
	}
	return target, syncDir(filepath.Dir(path))
}
