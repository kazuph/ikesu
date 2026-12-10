package guard

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// 承認画面に見せるスクリプトの中身の上限。全体の行数、1行の文字数、ファイルの数。
const (
	scriptViewLines    = 80
	scriptViewLineRune = 200
	scriptViewFiles    = 20
)

// scriptsText は、行の判定で読んだスクリプトの中身を承認画面に出す文。同じファイルは1回だけ。
// 秘密らしい値は1行ずつ伏せ字にしてから切る（伏せ字が行をまたいで、見せるべき行を隠さないため）。
func scriptsText(seen []scriptSeen) string {
	if len(seen) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("スクリプトの中身（ikesu が読みました。承認のあとで中身が変わっていたら実行しません）")
	left := scriptViewLines
	done := map[string]bool{}
	files := 0
	for _, s := range seen {
		if done[s.name] {
			continue
		}
		done[s.name] = true
		files++
		if files > scriptViewFiles {
			continue
		}
		lines := strings.Split(strings.TrimSuffix(string(s.data), "\n"), "\n")
		if len(s.data) == 0 {
			lines = nil
		}
		fmt.Fprintf(&b, "\n--- %s（%d 行・sha256 %s）", showPath(s.name), len(lines), hex.EncodeToString(s.sum[:6]))
		masked := maskScriptLines(lines)
		shown := min(len(lines), left)
		for n := range shown {
			fmt.Fprintf(&b, "\n%4d  %s", n+1, showLine(masked[n]))
		}
		left -= shown
		if shown < len(lines) {
			fmt.Fprintf(&b, "\n      …（ほか %d 行は省きました。全体は %s を開いて見てください）", len(lines)-shown, showPath(s.name))
		}
	}
	if files > scriptViewFiles {
		fmt.Fprintf(&b, "\n…（ほか %d 個のファイルは省きました。承認のあとで中身が変わっていないかは全部確かめます）", files-scriptViewFiles)
	}
	return b.String()
}

var (
	// 名前が秘密らしい代入・項目（API_TOKEN=…、password: …、"api_key": "…"、--password=…）。
	secretAssign = regexp.MustCompile(`(?i)(["']?[A-Za-z0-9_.-]*(?:token|secret|passw(?:or)?d|pass|pwd|api[_-]?key|access[_-]?key|private[_-]?key|credential|auth|cookie|session|_pat|_key)["']?\s*(?:=|:)\s*)("[^"]*"?|'[^']*'?|[^\s;&|)"']+)`)
	// 見出しに値を書く形（Authorization: Bearer …、X-Api-Key: …）。
	secretHeader = regexp.MustCompile(`(?i)((?:authorization|proxy-authorization)\s*:\s*(?:bearer|basic|token)?\s*|x-[a-z-]*(?:key|token|auth)[a-z-]*\s*:\s*)([^\s"']+)`)
	// curl -u user:pass、mysql -pPASS、--user=user:pass。
	secretUserPass = regexp.MustCompile(`((?:^|\s)(?:-u\s*|--user[=\s]+)[^\s:'"]+:)([^\s'"]+)`)
	secretShortP   = regexp.MustCompile(`((?:^|\s)-p)([^\s'"-][^\s'"]*)`)
	// よく知られた形の鍵（GitHub・Slack・AWS など）。
	secretShape = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|xox[abposr]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|sk-[A-Za-z0-9_-]{20,}|AIza[0-9A-Za-z_-]{30,})\b`)
)

// maskScriptLines は、スクリプトの各行の秘密らしい値を *** にする。PEM の鍵は中身の行ごと伏せる。
// 値に $( や ` や空白がある（コマンドを含みうる）ときは、人が読むべきなので伏せない。
func maskScriptLines(lines []string) []string {
	out := make([]string, len(lines))
	inPEM := false
	for n, line := range lines {
		switch {
		case strings.Contains(line, "-----BEGIN ") && strings.Contains(line, "PRIVATE KEY"):
			inPEM = !strings.Contains(line, "-----END ")
			out[n] = line
			continue
		case inPEM:
			if strings.Contains(line, "-----END ") {
				inPEM = false
				out[n] = line
			} else {
				out[n] = "***"
			}
			continue
		}
		masked := secretAssign.ReplaceAllStringFunc(line, func(m string) string {
			parts := secretAssign.FindStringSubmatch(m)
			if runsCode(parts[2]) {
				return m
			}
			return parts[1] + quoteMask(parts[2])
		})
		masked = secretHeader.ReplaceAllString(masked, "${1}***")
		masked = secretUserPass.ReplaceAllStringFunc(masked, func(m string) string {
			parts := secretUserPass.FindStringSubmatch(m)
			if runsCode(parts[2]) {
				return m
			}
			return parts[1] + "***"
		})
		masked = secretShortP.ReplaceAllStringFunc(masked, func(m string) string {
			parts := secretShortP.FindStringSubmatch(m)
			if runsCode(parts[2]) {
				return m
			}
			return parts[1] + "***"
		})
		out[n] = secretShape.ReplaceAllString(masked, "***")
	}
	return out
}

// runsCode は、値がコマンドを含みうる（$(…)・`…`・空白を含む引用）か。そういう値は人が読むべきなので伏せない。
func runsCode(value string) bool {
	return strings.Contains(value, "$(") || strings.Contains(value, "`") || strings.ContainsAny(value, " \t")
}

// quoteMask は、値の引用符を残して中身を伏せる（"…" → "***"）。$NAME だけの値は伏せない。
func quoteMask(value string) string {
	if strings.HasPrefix(value, "$") && !strings.ContainsAny(value[1:], "$\"'") {
		return value
	}
	if q := value[0]; q == '"' || q == '\'' {
		closing := ""
		if len(value) > 1 && value[len(value)-1] == q {
			closing = string(q)
		}
		return string(q) + "***" + closing
	}
	return "***"
}

// showLine は1行を、見えない文字・向きを変える文字を ⟨U+XXXX⟩ の形にし、長すぎれば切って出す。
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
			fmt.Fprintf(&b, "⟨0x%02X⟩", line[k])
		case unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r) || r == 0x2028 || r == 0x2029:
			fmt.Fprintf(&b, "⟨U+%04X⟩", r)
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
	return io.ReadAll(io.LimitReader(f, scriptFileLimit+1))
}

func sumOf(data []byte) []byte {
	sum := sha256.Sum256(data)
	return sum[:]
}
