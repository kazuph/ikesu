package sandbox

import (
	"fmt"
	"os"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// landlockRuleNetPort は LANDLOCK_RULE_NET_PORT（ABI 4）。
const landlockRuleNetPort = 2

// rulesetAttr は landlock_ruleset_attr の先頭2つ（ABI 4 から handled_access_net）。
type rulesetAttr struct {
	fs  uint64
	net uint64
}

type netPortAttr struct {
	allowed uint64
	port    uint64
}

// ABI は Landlock の版（使えなければ 0）。
func ABI() int {
	v, _, e := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if e != 0 {
		return 0
	}
	return int(v)
}

// writeAccess は、書き込みにあたる権利（abi の版で使えるものだけ）。
func writeAccess(abi int) uint64 {
	a := uint64(unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_REMOVE_DIR | unix.LANDLOCK_ACCESS_FS_REMOVE_FILE |
		unix.LANDLOCK_ACCESS_FS_MAKE_CHAR | unix.LANDLOCK_ACCESS_FS_MAKE_DIR | unix.LANDLOCK_ACCESS_FS_MAKE_REG |
		unix.LANDLOCK_ACCESS_FS_MAKE_SOCK | unix.LANDLOCK_ACCESS_FS_MAKE_FIFO | unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK | unix.LANDLOCK_ACCESS_FS_MAKE_SYM)
	if abi >= 2 {
		a |= unix.LANDLOCK_ACCESS_FS_REFER
	}
	if abi >= 3 {
		a |= unix.LANDLOCK_ACCESS_FS_TRUNCATE
	}
	return a
}

// fileAccess は、ファイル（フォルダでないもの）に付けられる書き込みの権利。
func fileAccess(abi int) uint64 {
	a := uint64(unix.LANDLOCK_ACCESS_FS_WRITE_FILE)
	if abi >= 3 {
		a |= unix.LANDLOCK_ACCESS_FS_TRUNCATE
	}
	return a
}

// writableDevices は、箱の中でも書き込んでよい端末とごみ箱のファイル。
var writableDevices = []string{"/dev/null", "/dev/tty", "/dev/zero", "/dev/full"}

// Restrict は、今のスレッド（とこれから起動するもの）に箱をかける。Exec の直前に、同じ
// ゴルーチンで呼ぶ（Landlock は呼んだスレッドにかかるので、スレッドを固定する）。
func Restrict(p Policy) error {
	abi := ABI()
	if abi < 1 {
		return ErrUnsupported
	}
	runtime.LockOSThread()
	attr := rulesetAttr{fs: writeAccess(abi)}
	size := unsafe.Sizeof(attr.fs)
	if abi >= 4 {
		size = unsafe.Sizeof(attr)
		if !p.Network {
			attr.net = unix.LANDLOCK_ACCESS_NET_BIND_TCP | unix.LANDLOCK_ACCESS_NET_CONNECT_TCP
		}
	} else if !p.Network {
		return fmt.Errorf("%w: 通信を止めるには Landlock の版 4 以上が要ります（この環境は %d）", ErrUnsupported, abi)
	}
	fd, _, e := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), size, 0)
	if e != 0 {
		return fmt.Errorf("landlock_create_ruleset: %w", e)
	}
	defer unix.Close(int(fd))
	for _, dir := range realPaths(p.Write) {
		if err := addPath(int(fd), dir, writeAccess(abi)); err != nil {
			return err
		}
	}
	for _, dev := range writableDevices {
		if _, err := os.Stat(dev); err == nil {
			if err := addPath(int(fd), dev, fileAccess(abi)); err != nil {
				return err
			}
		}
	}
	if attr.net != 0 {
		for _, port := range p.Ports {
			rule := netPortAttr{allowed: unix.LANDLOCK_ACCESS_NET_CONNECT_TCP, port: uint64(port)}
			if _, _, e := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, fd, landlockRuleNetPort, uintptr(unsafe.Pointer(&rule)), 0, 0, 0); e != 0 {
				return fmt.Errorf("landlock_add_rule port %d: %w", port, e)
			}
		}
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("no_new_privs: %w", err)
	}
	if _, _, e := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, fd, 0, 0); e != 0 {
		return fmt.Errorf("landlock_restrict_self: %w", e)
	}
	return nil
}

func addPath(ruleset int, path string, access uint64) error {
	f, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	defer unix.Close(f)
	rule := unix.LandlockPathBeneathAttr{Allowed_access: access, Parent_fd: int32(f)}
	if _, _, e := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(ruleset), unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&rule)), 0, 0, 0); e != 0 {
		return fmt.Errorf("landlock_add_rule %s: %w", path, e)
	}
	return nil
}

// Exec は、箱をかけてから argv を走らせる（戻るのは失敗したときだけ）。
func Exec(p Policy, argv []string, env []string) error {
	path, err := lookPath(argv[0])
	if err != nil {
		return err
	}
	if err := Restrict(p); err != nil {
		return err
	}
	return syscall.Exec(path, argv, env)
}
