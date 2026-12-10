//go:build darwin

package guard

import (
	"os"
	"syscall"
)

// statCtime は、ファイルの状態が最後に変わった時刻（ctime）。
func statCtime(info os.FileInfo) (sec, nsec int64, ok bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return st.Ctimespec.Sec, st.Ctimespec.Nsec, true
}
