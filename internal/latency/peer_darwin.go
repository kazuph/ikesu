package latency

import (
	"golang.org/x/sys/unix"
	"net"
	"unsafe"
)

type PeerIdentity struct {
	PID     int
	Version uint32
}

// PeerIdentityOf obtains the kernel's last socket operator and its audit-token
// generation; inconsistent or unavailable values cannot identify a peer.
func PeerIdentityOf(conn net.Conn) PeerIdentity {
	c, ok := conn.(*net.UnixConn)
	if !ok {
		return PeerIdentity{}
	}
	raw, err := c.SyscallConn()
	if err != nil {
		return PeerIdentity{}
	}
	var result PeerIdentity
	_ = raw.Control(func(fd uintptr) {
		pid, err := unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
		if err != nil || pid <= 1 {
			return
		}
		var token [8]uint32
		// SAFETY: 固定長の監査トークン配列のバイト数を求める。
		size := uint32(unsafe.Sizeof(token))
		// SAFETY: 同期の getsockopt に 32 バイトの出力配列と書き換え可能な長さを渡す。
		_, _, errno := unix.Syscall6(unix.SYS_GETSOCKOPT, fd, unix.SOL_LOCAL, unix.LOCAL_PEERTOKEN, uintptr(unsafe.Pointer(&token[0])), uintptr(unsafe.Pointer(&size)), 0)
		// SAFETY: 返却されたバイト数を固定長配列の実サイズと比較してから PID と世代を読む。
		if errno != 0 || size != uint32(unsafe.Sizeof(token)) || int(token[5]) != pid || token[7] == 0 {
			return
		}
		result = PeerIdentity{PID: pid, Version: token[7]}
	})
	return result
}

func PeerPID(conn net.Conn) int {
	c, ok := conn.(*net.UnixConn)
	if !ok {
		return 0
	}
	raw, err := c.SyscallConn()
	if err != nil {
		return 0
	}
	pid := 0
	_ = raw.Control(func(fd uintptr) {
		if value, err := unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID); err == nil {
			pid = value
		}
	})
	return pid
}
