package guard

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"sync"

	"golang.org/x/sys/unix"
)

// StopOutput は guard line の出力先。標準エラーが捨てられているとき（2>/dev/null を
// 付けた関数・ループの中の行）は、止めた理由がエージェントに届かず、シェルが止まった
// ことしか見えなくなる。そこで、標準エラーが捨てられているときだけ出力をためておき、
// 止めたときは標準出力にも写す。
//
// 写すのは、標準出力がシェルの起動時と同じ行き先（エージェントが読んでいる出力）の
// ときだけ。`cmd 2>/dev/null | xargs …` の次のコマンドや `$(…)` の受け取り先は
// 別の行き先なので写さない（理由の文が次のコマンドの入力や変数に入らないように）。
// 通したときは、ためた出力を元の標準エラーへそのまま出す。
type StopOutput struct {
	mu       sync.Mutex
	stderr   io.Writer
	stdout   io.Writer
	buffer   bytes.Buffer
	buffered bool
}

// NoStdoutIdentity は、起動時の標準出力が分からないときに guard refresh が返す値。
// どの記述子の FDIdentity とも一致しない。
const NoStdoutIdentity = "none"

// NewStopOutput は、stderr が /dev/null のときだけためる出力先を作る。
// startupStdout は、シェルの起動時に記録した標準出力の FDIdentity。
func NewStopOutput(stderr, stdout io.Writer, startupStdout string) *StopOutput {
	s := &StopOutput{stderr: stderr}
	if discarded(stderr) {
		s.buffered = true
		if id := FDIdentity(stdout); id != NoStdoutIdentity && id == startupStdout && !discarded(stdout) {
			s.stdout = stdout
		}
	}
	return s
}

func (s *StopOutput) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.buffered {
		return s.buffer.Write(p)
	}
	return s.stderr.Write(p)
}

// Finish は判定の後に1回呼ぶ。stopped なら、ためた出力を標準出力にも写す。
func (s *StopOutput) Finish(stopped bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.buffered {
		return
	}
	data := s.buffer.Bytes()
	_, _ = s.stderr.Write(data)
	if stopped && s.stdout != nil && len(bytes.TrimSpace(data)) > 0 {
		_, _ = io.WriteString(s.stdout, "ikesu guard: 標準エラーが捨てられているため、止めた理由を標準出力にも出します。\n")
		_, _ = s.stdout.Write(data)
	}
	s.buffer.Reset()
	s.buffered = false
}

// FDIdentity は、w が指す開いたファイルの種類・装置・番号。ファイルでないときや
// 番号が分からないときは NoStdoutIdentity。
func FDIdentity(w io.Writer) string {
	f, ok := w.(*os.File)
	if !ok || f == nil {
		return NoStdoutIdentity
	}
	return fdIdentity(int(f.Fd()))
}

// FDIdentityOf は、記述子 fd の FDIdentity。
func FDIdentityOf(fd int) string { return fdIdentity(fd) }

func fdIdentity(fd int) string {
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Ino == 0 {
		return NoStdoutIdentity
	}
	return fmt.Sprintf("%o:%x:%x:%x", uint32(st.Mode)&unix.S_IFMT, uint64(st.Dev), uint64(st.Ino), uint64(st.Rdev))
}

var devNull = sync.OnceValue(func() *unix.Stat_t {
	var st unix.Stat_t
	if unix.Stat(os.DevNull, &st) != nil {
		return nil
	}
	return &st
})

// discarded は、w が /dev/null を指すファイルか。ファイルでなければ false。
func discarded(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok || f == nil {
		return false
	}
	var st unix.Stat_t
	if unix.Fstat(int(f.Fd()), &st) != nil {
		return false
	}
	null := devNull()
	return null != nil && uint32(st.Mode)&unix.S_IFMT == unix.S_IFCHR && st.Rdev == null.Rdev
}
