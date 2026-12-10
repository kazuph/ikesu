//go:build linux || darwin

package sandbox

import (
	"os"
	"path/filepath"
	"syscall"
)

// ownDir は、p の実際の場所が、今のユーザーの持ち物のフォルダならその場所を返す。
func ownDir(p string) (string, bool) {
	if p == "" {
		return "", false
	}
	real, err := filepath.EvalSymlinks(filepath.Clean(p))
	if err != nil {
		return "", false
	}
	fi, err := os.Stat(real)
	if err != nil || !fi.IsDir() {
		return "", false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Getuid() {
		return "", false
	}
	return real, true
}
