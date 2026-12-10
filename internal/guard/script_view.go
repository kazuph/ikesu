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
		masked := maskScriptLines(lines, shown)
		hid := false
		for n := range shown {
			mark := " "
			if masked[n] != lines[n] {
				mark, hid = "*", true
			}
			fmt.Fprintf(&b, "\n%4d%s %s", n+1, mark, showLine(masked[n]))
		}
		if hid {
			// 伏せ字の形はコードとも読めることがあるので、伏せたことを必ず見せる。
			fmt.Fprintf(&b, "\n      （* の行は秘密らしい値を *** にしました。*** の部分がコマンドとして動かないか、承認の前に %s を開いて確かめてください）", showPath(s.name))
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

// 伏せ字は、値がコマンドとして動くことのない、はっきりした形だけにかける（人に見せるべき
// コードを隠すほうが、秘密が見えるより悪いため）。伏せる値はシェルの記号を含まない文字の並びで、
// /・.・~・- で始まらないもの。
const plainValue = `(?:"[A-Za-z0-9_+@%,][A-Za-z0-9._~+/=:@%,-]*"|'[A-Za-z0-9_+@%,][A-Za-z0-9._~+/=:@%,-]*'|[A-Za-z0-9_+@%,][A-Za-z0-9._~+/=:@%,-]*)`

const secretName = `[A-Za-z0-9_]*(?i:token|secret|password|passwd|passphrase|api_?key|access_?key|private_?key|credential)[A-Za-z0-9_]*|[A-Za-z0-9_]*_PAT`

var (
	// 行全体が1つの代入（export TOKEN=… など）。値が鍵らしいでたらめな並びのときだけ伏せる。
	secretAssignLine = regexp.MustCompile(`^(\s*(?:(?:export|readonly|local|declare(?:\s+-[a-zA-Z]+)?|typeset(?:\s+-[a-zA-Z]+)?)\s+)?(` + secretName + `)=)(` + plainValue + `)(\s*(?:#.*)?)$`)
	// 引用符の中の見出し（"Authorization: Bearer …"、'X-Api-Key: …'）。値の直後が閉じる引用符のときだけ。
	secretHeader = regexp.MustCompile(`(?i)(["'](?:authorization|proxy-authorization)\s*:\s*(?:bearer|basic|token)\s+|["']x-[a-z-]*(?:key|token)[a-z-]*\s*:\s*)([A-Za-z0-9._~+/=:@%-]+)(["'])`)
	// URL の中の user:pass@。
	secretURL = regexp.MustCompile(`(://[A-Za-z0-9._~%-]+:)([A-Za-z0-9._~%+=-]+)(@)`)
	// --password=… などの、値を = でつないだ形。
	secretFlag = regexp.MustCompile(`((?:^|\s)--(?:password|passwd|token|secret|api-key|access-key)=)(` + plainValue + `)($|\s)`)
	// コマンドごとの形（区切りの中の、そのコマンドの直後だけ）。
	secretMySQL   = regexp.MustCompile(`^(\s*(?:mysql|mysqldump|mysqladmin|mariadb|mariadb-dump)(?:\s+-[a-zA-Z-][^\s]*)*?\s+-p)([A-Za-z0-9._~+=:@%,]+)($|\s)`)
	secretSSHPass = regexp.MustCompile(`^(\s*sshpass\s+-p\s*)(` + plainValue + `)(\s)`)
	secretCurlU   = regexp.MustCompile(`^(\s*curl\b.*?\s(?:-u\s*|--user[=\s]+)["']?[A-Za-z0-9._~@%+-]+:)([A-Za-z0-9._~+/=@%,-]+)(["']?(?:$|\s))`)
	// よく知られた形の鍵。= : 引用符の直後だけ（コマンドの名前やパスの一部は伏せない）。
	secretShape = regexp.MustCompile(`([=:"']\s*)(gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|xox[abposr]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|sk-[A-Za-z0-9_-]{20,}|AIza[0-9A-Za-z_-]{30,})($|[\s"',;])`)
	// 秘密鍵を書き出すだけの heredoc（cat・tee の <<）。ほかのコマンドへの heredoc の中は伏せない。
	heredocStart = regexp.MustCompile(`^\s*(?:cat|tee)\b[^|;&#'"<` + "`" + `$]*<<-?\s*(?:'([A-Za-z_][A-Za-z0-9_]*)'|"([A-Za-z_][A-Za-z0-9_]*)"|([A-Za-z_][A-Za-z0-9_]*))\s*(?:>\s*[A-Za-z0-9._/~-]+)?\s*$`)
	// でたらめな文字の並び（鍵・トークンらしい）。コマンドの名前やファイルの名前にはならない形。
	randomValue  = regexp.MustCompile(`^[A-Za-z0-9_+=][A-Za-z0-9_+/=-]{11,}$`)
	pemBody      = regexp.MustCompile(`^\s*[A-Za-z0-9+=][A-Za-z0-9+/=]{15,}\s*$`)
	segmentSplit = regexp.MustCompile(`;|&&|\|\||\||&`)
)

// maskScriptLines は、スクリプトの先頭 shown 行の秘密らしい値を *** にする。
func maskScriptLines(all []string, shown int) []string {
	out := make([]string, shown)
	heredocEnd := ""
	inPEM := false
	for n, line := range all[:shown] {
		out[n] = line
		if heredocEnd != "" {
			// heredoc の中（データ）。PEM の秘密鍵の本文だけを伏せる。
			trimmed := strings.TrimSpace(line)
			switch {
			case trimmed == heredocEnd:
				heredocEnd, inPEM = "", false
			case strings.HasPrefix(trimmed, "-----BEGIN ") && strings.Contains(trimmed, "PRIVATE KEY"):
				inPEM = true
			case strings.HasPrefix(trimmed, "-----END "):
				inPEM = false
			case inPEM && pemBody.MatchString(line):
				out[n] = "***"
			}
			continue
		}
		if m := heredocStart.FindStringSubmatch(line); m != nil {
			heredocEnd = m[1] + m[2] + m[3]
		}
		masked := line
		if m := secretAssignLine.FindStringSubmatch(masked); m != nil && looksRandom(m[3]) {
			masked = m[1] + quoteMask(m[3]) + m[4]
		}
		masked = secretHeader.ReplaceAllString(masked, "${1}***${3}")
		masked = secretURL.ReplaceAllString(masked, "${1}***${3}")
		masked = secretFlag.ReplaceAllStringFunc(masked, func(m string) string {
			parts := secretFlag.FindStringSubmatch(m)
			return parts[1] + quoteMask(parts[2]) + parts[3]
		})
		masked = maskSegments(masked)
		out[n] = secretShape.ReplaceAllString(masked, "${1}***${3}")
	}
	return out
}

// maskSegments は、; | & で区切った区切りごとに、そのコマンドの直後のパスワードだけを伏せる。
func maskSegments(line string) string {
	bounds := segmentSplit.FindAllStringIndex(line, -1)
	var b strings.Builder
	start := 0
	for k := 0; k <= len(bounds); k++ {
		end := len(line)
		if k < len(bounds) {
			end = bounds[k][0]
		}
		segment := line[start:end]
		for _, re := range []*regexp.Regexp{secretMySQL, secretSSHPass, secretCurlU} {
			segment = re.ReplaceAllStringFunc(segment, func(m string) string {
				parts := re.FindStringSubmatch(m)
				return parts[1] + quoteMask(parts[2]) + parts[3]
			})
		}
		b.WriteString(segment)
		if k < len(bounds) {
			b.WriteString(line[bounds[k][0]:bounds[k][1]])
			start = bounds[k][1]
		}
	}
	return b.String()
}

// looksRandom は、値が鍵・トークンらしいでたらめな文字の並び（12 文字以上で、英字と数字の両方を
// 含み、. や / で始まらない）か。そうでない値（reboot・evil.sh など）はコマンドとして使われうるので、
// 代入でも伏せない。
func looksRandom(value string) bool {
	v := strings.Trim(value, `"'`)
	return randomValue.MatchString(v) && strings.ContainsAny(v, "0123456789") && strings.IndexFunc(v, unicode.IsLetter) >= 0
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
