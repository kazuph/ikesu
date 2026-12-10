package sandbox

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Profile は、Seatbelt（sandbox-exec）の決まりの文章。後に書いた決まりが先の決まりより優先される。
// 書き込みは決めたフォルダと端末だけ、外への通信は unix のソケットと localhost だけにする。
func Profile(p Policy) string {
	var b strings.Builder
	b.WriteString("(version 1)\n(allow default)\n(deny file-write*)\n(allow file-write*\n")
	for _, dir := range realPaths(p.Write) {
		fmt.Fprintf(&b, " (subpath %s)\n", sbplString(dir))
	}
	b.WriteString(" (literal \"/dev/null\") (literal \"/dev/zero\") (literal \"/dev/tty\") (literal \"/dev/ptmx\") (regex #\"^/dev/ttys[0-9]+$\") (regex #\"^/dev/fd/\"))\n")
	protect, keep := protectPaths(p.Protect), protectPaths(p.Keep)
	if len(protect)+len(keep) > 0 {
		b.WriteString("(deny file-write*\n")
		for _, path := range protect {
			fmt.Fprintf(&b, " (subpath %s)\n", sbplString(path))
		}
		for _, path := range keep {
			fmt.Fprintf(&b, " (literal %s)\n", sbplString(path))
		}
		b.WriteString(")\n")
	}
	if !p.Network {
		b.WriteString("(deny network-outbound)\n(allow network-outbound (remote unix-socket) (remote ip \"localhost:*\"))\n")
	}
	return b.String()
}

// sbplString は SBPL の文字列（" と \ を逃がす）。
func sbplString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// protectPaths は守る場所を実際のパスにする。まだ無い場所（hooks の無いリポジトリなど）は、
// 親を実際のパスにして名前を付け直す（作られるのも止めるため）。
func protectPaths(paths []string) []string {
	var out []string
	for _, p := range paths {
		if real := realPaths([]string{p}); len(real) == 1 {
			out = append(out, real[0])
		} else if parent := realPaths([]string{filepath.Dir(p)}); len(parent) == 1 {
			out = append(out, filepath.Join(parent[0], filepath.Base(p)))
		}
	}
	return out
}
