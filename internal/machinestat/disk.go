//go:build darwin || linux

package machinestat

import "golang.org/x/sys/unix"

func diskAt(dir string) *Disk {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil || st.Blocks == 0 || st.Bsize <= 0 {
		return nil
	}
	size := uint64(st.Bsize)
	return &Disk{Free: st.Bavail * size, Total: st.Blocks * size}
}
