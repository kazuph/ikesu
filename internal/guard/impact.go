package guard

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// rm・mv の承認画面に添える「実際に起きること」。判定は変えない（数え切れなくても確認は出る）。
// 数えるのは時間（impactBudget）と件数（impactMaxEntries）の上限まで。上限を超えたら
// 「少なくとも」と書き、確認はそのまま出す。

const (
	impactBudget     = 300 * time.Millisecond
	impactMaxEntries = 20000
	impactIndexBytes = 64 << 20
	impactMaxLines   = 60
	impactMaxNotes   = 20
)

// impactTarget は、承認の時に見た対象の lstat の記録。承認のあとで変わっていないかを確かめる。
type impactTarget struct {
	path   string
	exists bool
	dev    uint64
	ino    uint64
	mode   uint32
	size   int64
	mtime  int64
	ctime  int64
}

type commandImpact struct {
	lines   []string
	targets []impactTarget
	scripts []scriptSeen // 行の判定で読んだスクリプト（中身が変わっていないかを見る）
}

func snapshotTarget(path string) impactTarget {
	t := impactTarget{path: path}
	info, err := os.Lstat(path)
	if err != nil {
		return t
	}
	t.exists = true
	t.mode, t.size, t.mtime = uint32(info.Mode()), info.Size(), info.ModTime().UnixNano()
	if sec, nsec, ok := statCtime(info); ok {
		t.ctime = sec*1e9 + nsec
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		t.dev, t.ino = uint64(st.Dev), st.Ino //nolint:unconvert // darwin と linux で Dev の型が違う
	}
	return t
}

// changed は、承認の時に見た対象のどれかが、今は別物（作り直し・中身の変更・消えた・現れた）か。
// 変わったものの名前を返す。見るのは名前を挙げた対象そのものだけで、フォルダの奥に後から
// 足されたものは見ない（フォルダの直下が変わればフォルダの更新時刻で分かる）。
func (c commandImpact) changed() []string {
	var out []string
	for _, t := range c.targets {
		if now := snapshotTarget(t.path); now != t {
			out = append(out, showPath(t.path))
		}
	}
	return append(out, changedScripts(c.scripts)...)
}

// added は、now にあって c に無い対象（返事を待つ間にグロブが新しく一致したものなど）。
func (c commandImpact) added(now commandImpact) []string {
	seen := map[string]bool{}
	for _, t := range c.targets {
		seen[t.path] = true
	}
	var out []string
	for _, t := range now.targets {
		if !seen[t.path] {
			seen[t.path] = true
			out = append(out, showPath(t.path))
		}
	}
	return out
}

// text は承認画面の本文に足す文。何も分からなければ空。
func (c commandImpact) text() string {
	if len(c.lines) == 0 {
		return ""
	}
	lines := c.lines
	if len(lines) > impactMaxLines {
		lines = append(lines[:impactMaxLines:impactMaxLines], fmt.Sprintf("- ほか %d 行は省きました", len(c.lines)-impactMaxLines))
	}
	return "実際に起きること（ikesu が数えました）\n" + strings.Join(lines, "\n")
}

// impactOf は、i が rm か mv のとき、その影響を数える。
func impactOf(i Input) commandImpact {
	switch filepath.Base(i.Command) {
	case "rm":
		return rmImpact(i)
	case "mv":
		return mvImpact(i)
	}
	return commandImpact{}
}

// impactOperands は、オプションと対象を分ける。takes は値を取るオプションの綴り（"t" のような1文字か
// "--target-directory" のような長い名前）から、values の鍵への対応。長い名前は GNU と同じく、
// ほかと紛れない頭の部分だけでもよい。opts にはオプションを書かれた順に入れる（短いものは1文字ずつ
// "-x"、長いものは正式な名前）。longs はそのコマンドの長い名前の一覧。
func impactOperands(args []string, takes map[string]string, longs []string) (opts []string, values map[string]string, operands []string) {
	values = map[string]string{}
	for k := 0; k < len(args); k++ {
		a := args[k]
		if a == "--" {
			return opts, values, append(operands, args[k+1:]...)
		}
		if strings.HasPrefix(a, "--") {
			name, value, hasValue := strings.Cut(a, "=")
			name = longOption(name, longs)
			if key, ok := takes[name]; ok {
				if !hasValue && k+1 < len(args) {
					k++
					value = args[k]
				}
				values[key] = value
				continue
			}
			opts = append(opts, name)
			continue
		}
		if len(a) > 1 && strings.HasPrefix(a, "-") {
			for n := 1; n < len(a); n++ {
				letter := a[n : n+1]
				if key, ok := takes[letter]; ok {
					value := a[n+1:]
					if value == "" && k+1 < len(args) {
						k++
						value = args[k]
					}
					values[key] = value
					break
				}
				opts = append(opts, "-"+letter)
			}
			continue
		}
		operands = append(operands, a)
	}
	return opts, values, operands
}

// longOption は、長いオプションの頭の部分を正式な名前にする（紛れるときと無いときはそのまま）。
func longOption(name string, longs []string) string {
	found := ""
	for _, l := range longs {
		if l == name {
			return l
		}
		if len(name) > 2 && strings.HasPrefix(l, name) {
			if found != "" {
				return name
			}
			found = l
		}
	}
	if found != "" {
		return found
	}
	return name
}

func hasOption(opts []string, names ...string) bool {
	for _, o := range opts {
		for _, n := range names {
			if o == n {
				return true
			}
		}
	}
	return false
}

// lastOption は、names のうち最後に書かれたもの（-f・-i・-n は最後のものが効く）。
func lastOption(opts []string, names ...string) string {
	last := ""
	for _, o := range opts {
		for _, n := range names {
			if o == n {
				last = o
			}
		}
	}
	return last
}

// showPath は承認画面に出す名前。改行などの制御文字があれば、行を偽れないよう引用符で囲む。
func showPath(p string) string {
	for _, r := range p {
		if r != ' ' && !strconv.IsPrint(r) {
			return strconv.Quote(p)
		}
	}
	return p
}

// unresolved は、対象の文字がまだ確定していない（変数・ワイルドカード・置き換え）か。
func unresolved(p string) bool {
	return p == "" || strings.ContainsAny(p, "$`*?[{~")
}

func (i Input) impactPath(p string) string {
	if !filepath.IsAbs(p) {
		p = i.Cwd + "/" + p
	}
	// Lstat must see the link itself. The caller separately checks the
	// original operand's slash to decide whether to count the referent.
	if path := strings.TrimRight(p, "/"); path != "" {
		return path
	}
	return "/"
}

type impactCounter struct {
	deadline time.Time
	entries  int
	cut      bool
	files    int
	dirs     int
	links    int
	bytes    int64
	clean    int
	modified int
	outside  int  // 未追跡・無視・リポジトリの外
	unknown  int  // git の index を読めなかった
	partial  bool // 読めないフォルダがあった
	// uncertainClean は、index とは同じだが、.git も消えるかもしれないため「戻せる」と言えない数。
	uncertainClean int
	notes          []string
	indexes        map[string]*gitIndex
	removing       bool          // rm（.git ごと消えるかを見る）
	doomed         []doomedEntry // rm が消す対象
	// gitUncertain は、.git も消えるかを確かめられなかった理由。あれば「戻せる」とは書かない。
	gitUncertain string
}

type doomedEntry struct {
	path string
	info os.FileInfo
}

func (c *impactCounter) index(dir string) *gitIndex {
	root, gitDir, ok := findGitRepo(dir)
	if !ok {
		return nil
	}
	if idx, seen := c.indexes[root]; seen {
		return idx
	}
	if c.removing {
		switch c.gitDirDoomed(gitDir, commonGitDir(gitDir)) {
		case doomYes:
			// git の記録（.git）も消えるので、index にあっても戻せない。
			c.notes = append(c.notes, "注意: "+showPath(root)+" の git の記録（.git）も一緒に消えるため、git では戻せません")
			c.indexes[root] = &gitIndex{root: root, entries: map[string]gitIndexEntry{}}
			return c.indexes[root]
		case doomUnknown:
			c.gitUncertain = "時間が足りず、git の記録（.git）も消えるかを確かめられませんでした"
		case doomNo:
		}
	}
	idx, err := readGitIndex(root, gitDir, impactIndexBytes, c.deadline)
	if err != nil {
		idx = nil
	}
	c.indexes[root] = idx
	return idx
}

type doom int

const (
	doomNo doom = iota
	doomYes
	doomUnknown
)

// gitDirDoomed は、消す対象のどれかが git ディレクトリそのものか、その上か、その中か。
// 名前ではなく同じファイルかで比べる（シンボリックリンクを通った名前や、大文字と小文字を
// 区別しないファイルシステムの .GIT も同じものと分かる）。
func (c *impactCounter) gitDirDoomed(dirs ...string) doom {
	for _, g := range dirs {
		real, err := filepath.EvalSymlinks(g)
		if err != nil {
			continue
		}
		for a := real; ; {
			if time.Now().After(c.deadline) {
				return doomUnknown
			}
			if info, err := os.Lstat(a); err == nil {
				for _, d := range c.doomed {
					if os.SameFile(info, d.info) {
						return doomYes
					}
				}
			}
			parent := filepath.Dir(a)
			if parent == a {
				break
			}
			a = parent
		}
		gi, err := os.Stat(real)
		if err != nil {
			continue
		}
		for _, d := range c.doomed {
			for p := filepath.Dir(d.path); ; {
				if time.Now().After(c.deadline) {
					return doomUnknown
				}
				if info, err := os.Stat(p); err == nil && os.SameFile(info, gi) {
					return doomYes
				}
				parent := filepath.Dir(p)
				if parent == p {
					break
				}
				p = parent
			}
		}
	}
	return doomNo
}

// child は、時間の上限と読んだ index を分け合う、別に数える入れ物。
func (c *impactCounter) child() *impactCounter {
	return &impactCounter{deadline: c.deadline, indexes: c.indexes, removing: c.removing, doomed: c.doomed}
}

// count は path（lstat 済み）を1件数え、git で戻せるかを分ける。
func (c *impactCounter) count(path string, info fs.FileInfo, repo *gitIndex, inRepo bool) {
	c.entries++
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		c.links++
	case info.IsDir():
		c.dirs++
		return
	default:
		c.files++
		c.bytes += info.Size()
	}
	switch {
	case !inRepo:
		c.outside++
	case repo == nil:
		c.unknown++
	default:
		switch repo.state(path, info) {
		case gitClean:
			c.clean++
		case gitModified:
			c.modified++
		case gitUntracked, gitSubmodule:
			fallthrough
		default:
			c.outside++
		}
	}
}

// walk は root の下を数える（シンボリックリンクはたどらない）。上限で打ち切る。
func (c *impactCounter) walk(root string) {
	_, _, inRepo := findGitRepo(filepath.Dir(root))
	repo := c.index(filepath.Dir(root))
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if c.entries >= impactMaxEntries || time.Now().After(c.deadline) {
			c.cut = true
			return filepath.SkipAll
		}
		if err != nil {
			c.partial = true
			// WalkDir reports inaccessible directory contents after visiting the directory.
			return filepath.SkipDir
		}
		info, err := d.Info()
		if err == nil {
			if d.IsDir() {
				if g, err := os.Lstat(filepath.Join(path, ".git")); err == nil {
					switch {
					case g.IsDir() && c.removing:
						c.notes = append(c.notes, "注意: "+showPath(path)+" の git の記録（.git）も一緒に消えるため、その中は git では戻せません")
					case path != root || c.removing:
						c.notes = append(c.notes, "注意: "+showPath(path)+" は別の git リポジトリ（サブモジュールなど）です。その中のコミットしていない変更は戻せません")
					}
				}
			}
			c.count(path, info, repo, inRepo)
		} else {
			c.partial = true
		}
		return nil
	})
}

func (c *impactCounter) summary(verb string) []string {
	if c.entries == 0 && !c.cut {
		return nil
	}
	if c.gitUncertain != "" && c.clean > 0 {
		c.uncertainClean, c.clean = c.uncertainClean+c.clean, 0
	}
	at := ""
	if c.cut || c.partial {
		at = "少なくとも"
	}
	parts := []string{fmt.Sprintf("ファイル %s%d 個", at, c.files)}
	if c.dirs > 0 {
		parts = append(parts, fmt.Sprintf("フォルダ %d 個", c.dirs))
	}
	if c.links > 0 {
		parts = append(parts, fmt.Sprintf("シンボリックリンク %d 個", c.links))
	}
	parts = append(parts, "合計 "+humanBytes(c.bytes))
	lines := []string{"- " + verb + ": " + strings.Join(parts, "・")}
	if c.clean > 0 {
		lines = append(lines, fmt.Sprintf("- git で元に戻せる: %d 個（git に記録した中身から変わっていない）", c.clean))
	}
	var lost []string
	if c.outside > 0 {
		lost = append(lost, fmt.Sprintf("git に無い（未追跡・無視・リポジトリの外）%d 個", c.outside))
	}
	if c.modified > 0 {
		lost = append(lost, fmt.Sprintf("コミットしていない変更がある %d 個", c.modified))
	}
	if len(lost) > 0 {
		lines = append(lines, "- 元に戻せない: "+strings.Join(lost, "、"))
	}
	if c.unknown > 0 {
		lines = append(lines, fmt.Sprintf("- git で戻せるか分からない: %d 個（index を読めません）", c.unknown))
	}
	if c.uncertainClean > 0 {
		lines = append(lines, fmt.Sprintf("- git で戻せるか分からない: %d 個（%s）", c.uncertainClean, c.gitUncertain))
	}
	if c.partial {
		lines = append(lines, "- 読めないフォルダがあり、その中は数えていません")
	}
	if c.cut {
		lines = append(lines, fmt.Sprintf("- 数えるのを %d 個・%dms で打ち切りました。実際はもっと多い可能性があります", impactMaxEntries, impactBudget.Milliseconds()))
	}
	sort.Strings(c.notes)
	notes := c.notes
	if len(notes) > impactMaxNotes {
		notes = append(notes[:impactMaxNotes:impactMaxNotes], fmt.Sprintf("注意: ほか %d 件の注意は省きました", len(c.notes)-impactMaxNotes))
	}
	return append(lines, notes...)
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

func newImpactCounter() *impactCounter {
	return &impactCounter{deadline: time.Now().Add(impactBudget), indexes: map[string]*gitIndex{}}
}

var (
	rmLongs = []string{"--force", "--interactive", "--one-file-system", "--no-preserve-root", "--preserve-root", "--recursive", "--dir", "--verbose", "--help", "--version"}
	mvLongs = []string{"--backup", "--force", "--interactive", "--no-clobber", "--strip-trailing-slashes", "--suffix", "--target-directory", "--no-target-directory", "--update", "--verbose", "--context", "--exchange", "--no-copy", "--debug", "--help", "--version"}
)

func rmImpact(i Input) commandImpact {
	opts, _, operands := impactOperands(i.Args, nil, rmLongs)
	recursive := hasOption(opts, "-r", "-R", "--recursive")
	dirOK := hasOption(opts, "-d", "--dir")
	var out commandImpact
	c := newImpactCounter()
	c.removing = true
	for _, p := range operands {
		if unresolved(p) {
			c.gitUncertain = "名前が確定していない対象に .git が含まれるかもしれません"
			continue
		}
		abs := i.impactPath(p)
		info, err := os.Lstat(abs)
		if err != nil {
			continue
		}
		c.doomed = append(c.doomed, doomedEntry{abs, info})
		if info.Mode()&fs.ModeSymlink != 0 && strings.HasSuffix(p, "/") {
			// rm -r link/ はリンク先の中身を消す。
			if tinfo, err := os.Stat(abs); err == nil {
				c.doomed = append(c.doomed, doomedEntry{abs, tinfo})
			}
		}
	}
	for _, p := range operands {
		if unresolved(p) {
			out.lines = append(out.lines, "- "+showPath(p)+": 名前がまだ確定していないため数えられません")
			continue
		}
		abs := i.impactPath(p)
		out.targets = append(out.targets, snapshotTarget(abs))
		info, err := os.Lstat(abs)
		if err != nil {
			out.lines = append(out.lines, "- "+showPath(p)+": ありません")
			continue
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			target, terr := filepath.EvalSymlinks(abs)
			if strings.HasSuffix(p, "/") && terr == nil {
				// rm -r link/ はリンクではなく、リンク先の中身を消す。
				out.targets = append(out.targets, snapshotTarget(target))
				c.notes = append(c.notes, "注意: "+showPath(p)+" はシンボリックリンクで、末尾の / のためリンク先 "+showPath(target)+" の中身を消します")
				if tinfo, err := os.Lstat(target); err == nil && tinfo.IsDir() && recursive {
					c.walk(target)
					continue
				}
			}
			repo := c.index(filepath.Dir(abs))
			_, _, inRepo := findGitRepo(filepath.Dir(abs))
			c.count(abs, info, repo, inRepo)
			continue
		}
		if info.IsDir() {
			if !recursive && !dirOK {
				out.lines = append(out.lines, "- "+showPath(p)+": フォルダなので -r が無いと消えません")
				continue
			}
			c.walk(abs)
			continue
		}
		repo := c.index(filepath.Dir(abs))
		_, _, inRepo := findGitRepo(filepath.Dir(abs))
		c.count(abs, info, repo, inRepo)
	}
	out.lines = append(c.summary("消える"), out.lines...)
	return out
}

func mvImpact(i Input) commandImpact {
	opts, values, operands := impactOperands(i.Args, map[string]string{"t": "t", "--target-directory": "t", "S": "S", "--suffix": "S"}, mvLongs)
	// -f・-i・-n は最後に書いたものが効く（GNU も BSD も同じ）。
	noClobber := lastOption(opts, "-n", "--no-clobber", "-f", "--force", "-i", "--interactive")
	noClobberSet := noClobber == "-n" || noClobber == "--no-clobber"
	_, hasSuffix := values["S"]
	backup := hasOption(opts, "-b", "--backup") || hasSuffix
	dest, hasDest := values["t"]
	if !hasDest {
		if len(operands) < 2 {
			return commandImpact{}
		}
		dest, operands = operands[len(operands)-1], operands[:len(operands)-1]
	}
	var out commandImpact
	if unresolved(dest) {
		return commandImpact{lines: []string{"- 移し先 " + showPath(dest) + ": 名前がまだ確定していないため数えられません"}}
	}
	destAbs := i.impactPath(dest)
	stat := os.Stat
	if hasOption(opts, "-h") && !strings.HasSuffix(dest, "/") {
		stat = os.Lstat
	}
	destInfo, destErr := stat(destAbs)
	intoDir := destErr == nil && destInfo.IsDir() && !hasOption(opts, "-T", "--no-target-directory")
	if !intoDir {
		// フォルダへ移すときは、フォルダそのもの（ほかの出入りで変わる）ではなく、移した先の名前を見る。
		out.targets = append(out.targets, snapshotTarget(destAbs))
	}
	c := newImpactCounter()
	for _, p := range operands {
		if unresolved(p) {
			out.lines = append(out.lines, "- "+showPath(p)+": 名前がまだ確定していないため数えられません")
			continue
		}
		src := i.impactPath(p)
		out.targets = append(out.targets, snapshotTarget(src))
		if _, err := os.Lstat(src); err != nil {
			out.lines = append(out.lines, "- "+showPath(p)+": ありません")
			continue
		}
		target := destAbs
		if intoDir {
			target = filepath.Join(destAbs, filepath.Base(strings.TrimRight(src, "/")))
			out.targets = append(out.targets, snapshotTarget(target))
		}
		out.lines = append(out.lines, "- 移す: "+showPath(p)+" → "+showPath(target))
		info, err := os.Lstat(target)
		if err != nil {
			continue
		}
		switch {
		case noClobberSet:
			out.lines = append(out.lines, "  （"+showPath(target)+" はもうあるので、-n により移しません）")
		case backup:
			out.lines = append(out.lines, "  （"+showPath(target)+" はもうあり、控えを残して置き換えます）")
		case info.IsDir():
			c2 := c.child()
			c2.walk(target)
			out.lines = append(out.lines, "  上書き先 "+showPath(target)+" はフォルダです（空でなければ mv は失敗します）")
			out.lines = append(out.lines, indent(c2.summary("中にあるもの"))...)
		default:
			repo := c.index(filepath.Dir(target))
			_, _, inRepo := findGitRepo(filepath.Dir(target))
			c.count(target, info, repo, inRepo)
			out.lines = append(out.lines, "  "+showPath(target)+" はもうあり、置き換わって元の中身は消えます")
		}
	}
	// 数えた結果を先に出す（行が多いと後ろを省くため）。
	out.lines = append(c.summary("上書きで消える"), out.lines...)
	return out
}

func indent(lines []string) []string {
	out := make([]string, len(lines))
	for k, l := range lines {
		out[k] = "  " + l
	}
	return out
}
