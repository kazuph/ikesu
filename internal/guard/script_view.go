package guard

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// 承認画面に見せるスクリプトの中身の上限。全体の行数と、1行の文字数。
const (
	scriptViewLines    = 80
	scriptViewLineRune = 200
)

// scriptsText は、行の判定で読んだスクリプトの中身を承認画面に出す文。同じファイルは1回だけ。
func scriptsText(seen []scriptSeen) string {
	if len(seen) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("スクリプトの中身（ikesu が読みました。承認のあとで中身が変わっていたら実行しません）")
	left := scriptViewLines
	done := map[string]bool{}
	for _, s := range seen {
		if done[s.name] {
			continue
		}
		done[s.name] = true
		lines := strings.Split(strings.TrimSuffix(string(s.data), "\n"), "\n")
		if len(s.data) == 0 {
			lines = nil
		}
		fmt.Fprintf(&b, "\n--- %s（%d 行・sha256 %s）", showPath(s.name), len(lines), hex.EncodeToString(s.sum[:6]))
		shown := min(len(lines), left)
		for n := range shown {
			fmt.Fprintf(&b, "\n%4d  %s", n+1, showLine(lines[n]))
		}
		left -= shown
		if shown < len(lines) {
			fmt.Fprintf(&b, "\n      …（ほか %d 行は省きました。全体は %s を開いて見てください）", len(lines)-shown, showPath(s.name))
		}
	}
	return redact(b.String())
}

// showLine は1行を、制御文字を見える形にし、長すぎれば切って出す。
func showLine(line string) string {
	var b strings.Builder
	n := 0
	for k, r := range line {
		if n >= scriptViewLineRune {
			fmt.Fprintf(&b, "…（ほか %d 文字）", utf8.RuneCountInString(line[k:]))
			break
		}
		switch {
		case r == '\t':
			b.WriteRune(r)
		case r == utf8.RuneError && !strings.HasPrefix(line[k:], "�"):
			fmt.Fprintf(&b, "\\x%02x", line[k])
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, "\\x%02x", r)
		case r == 0x85 || r == 0x2028 || r == 0x2029 || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069:
			fmt.Fprintf(&b, "\\u%04x", r)
		default:
			b.WriteRune(r)
		}
		n++
	}
	return b.String()
}

// changedScripts は、承認の時に見せた中身から変わったスクリプトの名前。
func changedScripts(seen []scriptSeen) []string {
	var out []string
	done := map[string]bool{}
	for _, s := range seen {
		if done[s.name] {
			continue
		}
		done[s.name] = true
		data, err := readScriptAgain(s.name)
		if err != nil || !bytes.Equal(sumOf(data), s.sum[:]) {
			out = append(out, showPath(s.name))
		}
	}
	return out
}

// readScriptAgain は、読んだ時と同じやり方（シンボリックリンクはたどる、ふつうのファイルだけ、
// 上限まで）で、スクリプトをもう一度読む。
func readScriptAgain(name string) ([]byte, error) {
	fd, err := unix.Open(name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > scriptFileLimit {
		return nil, errGitIndexUnsupported
	}
	data, err := io.ReadAll(io.LimitReader(f, scriptFileLimit+1))
	if err != nil {
		return nil, err
	}
	return data, nil
}

func sumOf(data []byte) []byte {
	sum := sha256.Sum256(data)
	return sum[:]
}
