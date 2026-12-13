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

// rulesetAttr は landlock_ruleset_attr（ABI 4 から handled_access_net、ABI 6 から scoped）。
type rulesetAttr struct {
	fs     uint64
	net    uint64
	scoped uint64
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

// writableDevices は、箱の中でも書き込んでよい端末とごみ箱のファイル。/dev/pts は端末（自分の
// 標準エラーが端末のときの /dev/stderr も）、/dev/ptmx は新しい端末を開くため。端末への入力の
// 差し込みは seccomp で止める。
var writableDevices = []string{"/dev/null", "/dev/tty", "/dev/zero", "/dev/full", "/dev/ptmx", "/dev/pts"}

// writableDirs は、箱の中でも書き込んでよい共有メモリのフォルダ。
var writableDirs = []string{"/dev/shm"}

// Restrict は、今のスレッド（とこれから起動するもの）に箱をかける。Exec の直前に、同じ
// ゴルーチンで呼ぶ（Landlock は呼んだスレッドにかかるので、スレッドを固定する）。
func Restrict(p Policy) error {
	abi := ABI()
	if abi < 3 {
		// 版 3 より前は truncate(2) を止められず、外のファイルを空にできる。
		return fmt.Errorf("%w: Landlock の版 3 以上（カーネル 6.2 以上）が要ります（この環境は %d）", ErrUnsupported, abi)
	}
	if abi < 4 && !p.Network {
		return fmt.Errorf("%w: 通信を止めるには Landlock の版 4 以上が要ります（この環境は %d）", ErrUnsupported, abi)
	}
	runtime.LockOSThread()
	attr := rulesetAttr{fs: writeAccess(abi)}
	// SAFETY: Landlock ABI 3 の属性長は先頭のファイルアクセス項目のバイト数に等しい。
	size := unsafe.Sizeof(attr.fs)
	if abi >= 4 {
		// SAFETY: Landlock ABI 4 または 5 では scoped より手前の属性だけを渡すため、そのオフセットを長さにする。
		size = unsafe.Offsetof(attr.scoped)
		if !p.Network {
			attr.net = unix.LANDLOCK_ACCESS_NET_BIND_TCP | unix.LANDLOCK_ACCESS_NET_CONNECT_TCP
		}
	}
	if abi >= 6 {
		// SAFETY: Landlock ABI 6 以降には scoped を含む属性構造体の全バイトを渡す。
		size = unsafe.Sizeof(attr)
		// 箱の外のプロセスへのシグナルを止める。通信を止めるときは、外の abstract の unix ソケット
		// （パス名の無いもの）への接続も止める。
		attr.scoped = unix.LANDLOCK_SCOPE_SIGNAL
		if !p.Network {
			attr.scoped |= unix.LANDLOCK_SCOPE_ABSTRACT_UNIX_SOCKET
		}
	}
	// SAFETY: 同期の Landlock 呼び出しに属性のアドレスと ABI に合う有効なバイト数を渡す。
	fd, _, e := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), size, 0)
	if e != 0 {
		return fmt.Errorf("landlock_create_ruleset: %w", e)
	}
	defer unix.Close(int(fd))
	for _, dir := range append(realPaths(p.Write), realPaths(writableDirs)...) {
		if err := addPath(int(fd), dir, writeAccess(abi)); err != nil {
			return err
		}
	}
	for _, dev := range writableDevices {
		fi, err := os.Stat(dev)
		if err != nil {
			continue
		}
		access := fileAccess(abi)
		if fi.IsDir() {
			access = unix.LANDLOCK_ACCESS_FS_WRITE_FILE
		}
		if err := addPath(int(fd), dev, access); err != nil {
			return err
		}
	}
	if attr.net != 0 {
		// 待ち受けは、空いている番号（ポート 0）なら許す。接続は --port の番号だけ。
		_ = addPort(fd, 0, unix.LANDLOCK_ACCESS_NET_BIND_TCP)
		for _, port := range p.Ports {
			if err := addPort(fd, port, unix.LANDLOCK_ACCESS_NET_BIND_TCP|unix.LANDLOCK_ACCESS_NET_CONNECT_TCP); err != nil {
				return err
			}
		}
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("no_new_privs: %w", err)
	}
	if err := installSeccomp(!p.Network); err != nil {
		return err
	}
	if _, _, e := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, fd, 0, 0); e != 0 {
		return fmt.Errorf("landlock_restrict_self: %w", e)
	}
	return nil
}

func addPort(ruleset uintptr, port uint16, access uint64) error {
	rule := netPortAttr{allowed: access, port: uint64(port)}
	// SAFETY: ネットワーク属性を規則種別に対応する構造体に詰め、同期のカーネル呼び出しに直接渡す。
	if _, _, e := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, ruleset, landlockRuleNetPort, uintptr(unsafe.Pointer(&rule)), 0, 0, 0); e != 0 {
		return fmt.Errorf("landlock_add_rule port %d: %w", port, e)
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
	// SAFETY: 有効な親 FD を含む x/sys の属性のアドレスを同期呼び出しに渡し、呼出後に FD を閉じる。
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
