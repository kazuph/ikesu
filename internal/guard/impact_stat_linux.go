//go:build linux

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
	return int64(st.Ctim.Sec), int64(st.Ctim.Nsec), true //nolint:unconvert // 32ビット環境では型が違う
}
