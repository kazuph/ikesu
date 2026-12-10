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
		shown := min(len(lines), left)
		masked := maskScriptLines(lines[:shown])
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

// 伏せる値は、シェルの記号を含まない「ただの文字の並び」だけ（そうでない値はコマンドを
// 含みうるので、人が読めるよう伏せない）。/・.・~ で始まる値はファイルの名前なので伏せない。
const plainValue = `(?:"[A-Za-z0-9_+@%,-][A-Za-z0-9._~+/=:@%,-]*"|'[A-Za-z0-9_+@%,-][A-Za-z0-9._~+/=:@%,-]*'|[A-Za-z0-9_+@%,-][A-Za-z0-9._~+/=:@%,-]*)`

// end は、値の直後がシェルの区切りか行の終わりであること（値の一部だけを伏せて残りを隠さないため）。
const valueEnd = `(?:$|[\s;&|<>()"',}\]])`

var (
	// 名前が秘密らしい代入・項目（API_TOKEN=…、password: …、"api_key": "…"、--password=…、--password …）。
	secretAssign = regexp.MustCompile(`(?i)((?:["']?[A-Za-z0-9_.-]*(?:token|secret|passw(?:or)?d|passwd|pwd|api[_-]?key|access[_-]?key|private[_-]?key|credential|cookie|_pat|_key)["']?\s*[=:]\s*)|--[A-Za-z-]*(?:password|passwd|token|secret)[A-Za-z-]*\s+)(` + plainValue + `)(` + valueEnd + `)`)
	// 見出しに値を書く形（Authorization: Bearer …、X-Api-Key: …）。
	secretHeader = regexp.MustCompile(`(?i)((?:authorization|proxy-authorization)\s*:\s*(?:bearer\s+|basic\s+|token\s+)?|x-[a-z-]*(?:key|token)[a-z-]*\s*:\s*)(` + plainValue + `)(` + valueEnd + `)`)
	// URL の中の user:pass@。
	secretURL = regexp.MustCompile(`(://[A-Za-z0-9._~%-]+:)([A-Za-z0-9._~%+=-]+)(@)`)
	// curl -u user:pass。
	secretCurlUser = regexp.MustCompile(`((?:^|\s)(?:-u\s*|--user[=\s]+)["']?[A-Za-z0-9._~@%+-]+:)([A-Za-z0-9._~+/=@%,-]+)(` + valueEnd + `)`)
	// mysql・sshpass などの -pPASS・-p PASS。
	secretShortP     = regexp.MustCompile(`((?:^|\s)-p\s*)(` + plainValue + `)(` + valueEnd + `)`)
	passwordCommands = regexp.MustCompile(`(?:^|[\s;&|(/])(?:mysql|mysqldump|mysqladmin|mariadb|mariadb-dump|sshpass)(?:$|\s)`)
	// よく知られた形の鍵（GitHub・Slack・AWS など）。
	secretShape = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|xox[abposr]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|sk-[A-Za-z0-9_-]{20,}|AIza[0-9A-Za-z_-]{30,})\b`)
	pemBody     = regexp.MustCompile(`^\s*[A-Za-z0-9+/=]{16,}\s*$`)
)

// maskScriptLines は、スクリプトの各行の秘密らしい値を *** にする。シェルの記号を含む値は
// コマンドを含みうるので伏せない（人に見せるべきコードを隠すほうが、秘密が見えるより悪いため）。
// PEM の秘密鍵は、base64 だけの行を伏せる。
func maskScriptLines(lines []string) []string {
	out := make([]string, len(lines))
	inPEM := false
	for n, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "-----BEGIN ") && strings.Contains(trimmed, "PRIVATE KEY") {
			inPEM = true
			out[n] = line
			continue
		}
		if inPEM {
			if pemBody.MatchString(line) {
				out[n] = "***"
				continue
			}
			inPEM = false
		}
		masked := line
		if !strings.HasPrefix(trimmed, "alias ") {
			masked = maskValues(secretAssign, masked, func(key, _ string) bool { return !strings.Contains(strings.ToUpper(key), "ASKPASS") })
		}
		masked = maskValues(secretHeader, masked, func(_, value string) bool {
			// 「Bearer $(…)」の Bearer だけを値と読んだときは伏せない。
			return !has([]string{"bearer", "basic", "token"}, strings.ToLower(value))
		})
		masked = maskValues(secretCurlUser, masked, nil)
		if passwordCommands.MatchString(masked) {
			masked = maskValues(secretShortP, masked, nil)
		}
		masked = secretURL.ReplaceAllString(masked, "${1}***${3}")
		out[n] = secretShape.ReplaceAllString(masked, "***")
	}
	return out
}

// maskValues は re の2つ目の組（値）を伏せる。1つ目の組は名前、3つ目は値の後ろの区切り。
func maskValues(re *regexp.Regexp, line string, keep func(key, value string) bool) string {
	return re.ReplaceAllStringFunc(line, func(m string) string {
		parts := re.FindStringSubmatch(m)
		if keep != nil && !keep(parts[1], parts[2]) {
			return m
		}
		return parts[1] + quoteMask(parts[2]) + parts[3]
	})
}

// quoteMask は、値の引用符を残して中身を伏せる（"…" → "***"）。
func quoteMask(value string) string {
	if q := value[0]; q == '"' || q == '\'' {
		return string(q) + "***" + string(q)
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
