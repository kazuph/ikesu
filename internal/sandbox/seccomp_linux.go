package sandbox

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/unix"
)

// seccomp の決まり（Landlock で止められないものを足す）。
//   - いつも: 端末への入力の差し込み（ioctl の TIOCSTI・TIOCLINUX）。箱の外のシェルに行を打てるため。
//   - 通信を止めるとき: socket() を unix と TCP（AF_INET・AF_INET6 の SOCK_STREAM で、
//     protocol が 0 か IPPROTO_TCP）だけにする。UDP・MPTCP・raw・netlink などは作れない。
//     TCP の接続と待ち受けは Landlock が止める。io_uring は socket を seccomp を通らずに作れるので止める。
// 違う呼び出しの作法（x32 など）は止める。

const (
	bpfLd  = unix.BPF_LD | unix.BPF_W | unix.BPF_ABS
	bpfJeq = unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K
	bpfJge = unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K
	bpfAnd = unix.BPF_ALU | unix.BPF_AND | unix.BPF_K
	bpfRet = unix.BPF_RET | unix.BPF_K

	retAllow = unix.SECCOMP_RET_ALLOW
	retDeny  = unix.SECCOMP_RET_ERRNO | uint32(unix.EACCES)

	// seccomp_data の場所（little endian の下位 32 ビット）。
	offNr   = 0
	offArch = 4
	offArg0 = 16
	offArg1 = 24
	offArg2 = 32

	x32Bit    = 0x40000000
	tiocLinux = 0x541C
)

// bpf は、飛び先を名前で書ける小さな組み立て。
type bpf struct {
	code   []unix.SockFilter
	labels map[string]int
	jumps  []bpfJump
}

type bpfJump struct {
	at      int
	yes, no string
}

func (b *bpf) stmt(code uint16, k uint32) { b.code = append(b.code, unix.SockFilter{Code: code, K: k}) }

// jump は「値 == k（jge なら >=）なら yes、でなければ no」。空の名前は次の命令。
func (b *bpf) jump(code uint16, k uint32, yes, no string) {
	b.jumps = append(b.jumps, bpfJump{at: len(b.code), yes: yes, no: no})
	b.stmt(code, k)
}

func (b *bpf) label(name string) {
	if b.labels == nil {
		b.labels = map[string]int{}
	}
	b.labels[name] = len(b.code)
}

func (b *bpf) build() ([]unix.SockFilter, error) {
	for _, j := range b.jumps {
		for _, t := range []struct {
			name string
			off  *uint8
		}{{j.yes, &b.code[j.at].Jt}, {j.no, &b.code[j.at].Jf}} {
			if t.name == "" {
				continue
			}
			to, ok := b.labels[t.name]
			d := to - j.at - 1
			if !ok || d < 0 || d > 255 {
				return nil, fmt.Errorf("seccomp: 飛び先 %q が作れません", t.name)
			}
			*t.off = uint8(d)
		}
	}
	return b.code, nil
}

// seccompProgram は決まりの命令列。blockNet は通信を止めるか。
func seccompProgram(arch uint32, blockNet bool) ([]unix.SockFilter, error) {
	var b bpf
	b.stmt(bpfLd, offArch)
	b.jump(bpfJeq, arch, "", "deny")
	b.stmt(bpfLd, offNr)
	b.jump(bpfJge, x32Bit, "deny", "")
	b.jump(bpfJeq, unix.SYS_IOCTL, "ioctl", "")
	if blockNet {
		b.jump(bpfJeq, unix.SYS_SOCKET, "socket", "")
		b.jump(bpfJeq, unix.SYS_IO_URING_SETUP, "deny", "")
	}
	b.stmt(bpfRet, retAllow)

	b.label("ioctl")
	b.stmt(bpfLd, offArg1)
	b.jump(bpfJeq, unix.TIOCSTI, "deny", "")
	b.jump(bpfJeq, tiocLinux, "deny", "")
	b.stmt(bpfRet, retAllow)

	if blockNet {
		b.label("socket")
		b.stmt(bpfLd, offArg0)
		b.jump(bpfJeq, unix.AF_UNIX, "allow", "")
		b.jump(bpfJeq, unix.AF_INET, "inet", "")
		b.jump(bpfJeq, unix.AF_INET6, "inet", "deny")
		b.label("inet")
		b.stmt(bpfLd, offArg1)
		b.stmt(bpfAnd, 0xf) // SOCK_NONBLOCK・SOCK_CLOEXEC を外す
		b.jump(bpfJeq, unix.SOCK_STREAM, "", "deny")
		b.stmt(bpfLd, offArg2)
		b.jump(bpfJeq, 0, "allow", "")
		b.jump(bpfJeq, unix.IPPROTO_TCP, "allow", "deny")
		b.label("allow")
		b.stmt(bpfRet, retAllow)
	}

	b.label("deny")
	b.stmt(bpfRet, retDeny)
	return b.build()
}

// installSeccomp は決まりをかける（PR_SET_NO_NEW_PRIVS の後に呼ぶ）。
func installSeccomp(blockNet bool) error {
	if auditArch == 0 {
		if blockNet {
			return fmt.Errorf("%w: この CPU では UDP などの通信を止められません", ErrUnsupported)
		}
		return nil
	}
	code, err := seccompProgram(auditArch, blockNet)
	if err != nil {
		return err
	}
	prog := unix.SockFprog{Len: uint16(len(code)), Filter: &code[0]}
	// SAFETY: SockFprog を同期呼び出しに直接渡す。Filter は構築済みの SockFilter 配列を参照し、Len にその要素数を渡す。
	if _, _, e := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, 0, uintptr(unsafe.Pointer(&prog))); e != 0 {
		return fmt.Errorf("seccomp: %w", e)
	}
	return nil
}
