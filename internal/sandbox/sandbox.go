// Package sandbox は、コマンドを「書き込みは決めたフォルダの中だけ、外への通信は止める」箱の中で
// 走らせる試作（2026-12-10）。Linux は Landlock、macOS は Seatbelt（sandbox-exec）を使う。
//
// 箱はコマンドの文字列を読まずに、OS がファイルの書き込みと通信を止める。読むことと、すでに
// 開いている記述子（標準出力など）への書き込みは止めない。
package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Policy は箱の決まり。
type Policy struct {
	// Write は書き込んでよいフォルダ（その下も含む）。
	Write []string
	// Network が true なら外への通信を止めない。
	Network bool
	// Ports は Network が false でも接続してよい TCP のポート（Linux だけ。macOS は localhost を通す）。
	Ports []uint16
	// Protect は Write の中でも書かせない場所とその下（macOS だけ。Landlock は許す決まりしか
	// 書けないため、Linux では守れない）。
	Protect []string
	// Keep は、名前を変えたり置き換えたりさせない場所（その下は書ける。macOS だけ）。
	Keep []string
}

// ErrUnsupported は、この OS（またはカーネル）では箱を作れないこと。
var ErrUnsupported = errors.New("この環境では箱（sandbox）を作れません")

// DefaultWrite は、既定で書き込んでよいフォルダ。作業ツリー（cwd を含む git の作業ツリー。
// 無ければ cwd）、git worktree の .git と共有の .git、一時フォルダ、go build のキャッシュ
// （箱の中でもビルドと試験を走らせるため）。一時フォルダとキャッシュは環境変数（TMPDIR・
// XDG_CACHE_HOME）では広げられないよう、決まった場所だけにする。
//
// 作業ツリーのフォルダは、箱の外を広く書かせないよう次のときだけ入れる（fail closed。2026-12-14）。
//   - "/"・HOME・HOME の上のフォルダ（/Users など）は、git の作業ツリーであっても入れない。
//   - git の作業ツリーの外の cwd は、HOME より下のフォルダのときだけ入れる。それ以外（/ や /opt の
//     下など）では作業ツリーのフォルダを入れない（一時フォルダとキャッシュだけ）。
func DefaultWrite(cwd string) []string {
	tree, inGit := worktreeRoot(cwd)
	home, homeErr := os.UserHomeDir()
	var out []string
	if treeWritable(tree, inGit, home, homeErr == nil) {
		out = append(out, tree)
		out = append(out, GitDirs(tree)...)
	}
	out = append(out, tempDirs()...)
	if homeErr == nil {
		// HOME は箱を呼ぶ側が決められる。symlink を含まない、自分のフォルダのときだけ使う
		// （/tmp の中に作った symlink で外へ向けられないように）。
		cache := filepath.Clean(goBuildCache(home))
		if real, ok := ownDir(cache); ok && real == cache {
			out = append(out, cache)
		}
	}
	return out
}

// DefaultProtect は、作業ツリーの .git（と git worktree の .git・共有の .git）のうち、書き換えると
// 箱の外で走る git に仕掛けを残せるもの: hooks・config・config.worktree、ほかの .git を指させる
// commondir と、git worktree の gitdir・commondir、サブモジュールの .git（modules）。
func DefaultProtect(cwd string) []string {
	var out []string
	for _, d := range gitDirsWithOwn(Worktree(cwd)) {
		for _, name := range []string{"hooks", "config", "config.worktree", "commondir", "modules"} {
			out = append(out, filepath.Join(d, name))
		}
		links, _ := filepath.Glob(filepath.Join(d, "worktrees", "*"))
		for _, link := range links {
			out = append(out, filepath.Join(link, "commondir"), filepath.Join(link, "gitdir"), filepath.Join(link, "config.worktree"))
		}
	}
	return out
}

// DefaultKeep は、名前を変えたり置き換えたりさせない場所（中は書ける）。作業ツリーの .git と、
// それが指す .git。置き換えると、守った hooks の代わりに偽の .git を指させられるため。
func DefaultKeep(cwd string) []string {
	tree := Worktree(cwd)
	return append([]string{filepath.Join(tree, ".git")}, GitDirs(tree)...)
}

func gitDirsWithOwn(tree string) []string {
	dirs := GitDirs(tree)
	if fi, err := os.Lstat(filepath.Join(tree, ".git")); err == nil && fi.IsDir() {
		dirs = append(dirs, filepath.Join(tree, ".git"))
	}
	return dirs
}

// GitDirs は、作業ツリーの .git がファイル（git worktree で作った作業ツリー）のとき、その指す
// .git の場所と、共有の .git。commit などはそこへ書くため。.git のファイルは作業ツリーの中にあり、
// 箱の中から書き換えられるので、git が作ったとおりの形（指す先の gitdir が逆にこの作業ツリーを指し、
// 指す先が共有の .git の worktrees/<名前> である）のときだけ信じる。
func GitDirs(tree string) []string {
	own := filepath.Join(tree, ".git")
	if fi, err := os.Lstat(own); err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	b, err := os.ReadFile(own)
	if err != nil {
		return nil
	}
	line := strings.TrimSpace(string(b))
	if !strings.HasPrefix(line, "gitdir:") {
		return nil
	}
	dir := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(tree, dir)
	}
	dir = filepath.Clean(dir)
	back, err := os.ReadFile(filepath.Join(dir, "gitdir"))
	if err != nil {
		return nil
	}
	backPath := strings.TrimSpace(string(back))
	if !filepath.IsAbs(backPath) {
		backPath = filepath.Join(dir, backPath)
	}
	if !samePath(backPath, own) {
		return nil
	}
	c, err := os.ReadFile(filepath.Join(dir, "commondir"))
	if err != nil {
		return nil
	}
	common := strings.TrimSpace(string(c))
	if !filepath.IsAbs(common) {
		common = filepath.Join(dir, common)
	}
	common = filepath.Clean(common)
	if filepath.Base(filepath.Dir(dir)) != "worktrees" || !samePath(filepath.Dir(filepath.Dir(dir)), common) {
		return nil
	}
	return []string{dir, common}
}

// samePath は、2つのパスが同じ場所か（symlink をたどって比べる）。
func samePath(a, b string) bool {
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && ra == rb
}

// goBuildCache は go build のキャッシュ（GOCACHE を決めていないときの場所）。
func goBuildCache(home string) string {
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Caches", "go-build")
	}
	return filepath.Join(home, ".cache", "go-build")
}

// tempDirs は一時フォルダ。/tmp と、macOS ではユーザーごとの一時フォルダ（/var/folders の下の
// ときだけ）。TMPDIR をほかへ向けても広がらない。
func tempDirs() []string {
	out := []string{"/tmp"}
	if runtime.GOOS == "darwin" {
		// 実際の場所が /private/var/folders の下の、自分のフォルダのときだけ（.. や symlink で外へ
		// 向けられないように）。
		if real, ok := ownDir(os.Getenv("TMPDIR")); ok && darwinUserTemp(real) {
			out = append(out, real)
		}
	}
	return out
}

// darwinUserTemp は、p が macOS のユーザーごとの一時フォルダそのもの
// （/private/var/folders/<2文字>/<名前>/T）か。その下の任意のフォルダへ TMPDIR を向けても、
// 書ける場所を一時フォルダの外（同じ T の下の別の作業フォルダなど）へ移せないようにする。
func darwinUserTemp(p string) bool {
	rel, ok := strings.CutPrefix(p, "/private/var/folders/")
	if !ok {
		return false
	}
	parts := strings.Split(rel, "/")
	return len(parts) == 3 && parts[0] != "" && parts[1] != "" && parts[2] == "T"
}

// Worktree は cwd を含む git の作業ツリーの一番上（.git がある場所）。無ければ cwd。
func Worktree(cwd string) string {
	tree, _ := worktreeRoot(cwd)
	return tree
}

// worktreeRoot は cwd を含む git の作業ツリーの一番上と、見つかったか。無ければ cwd と false。
func worktreeRoot(cwd string) (string, bool) {
	for dir := filepath.Clean(cwd); ; {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return filepath.Clean(cwd), false
		}
		dir = parent
	}
}

// treeWritable は、作業ツリーのフォルダ（tree）を書ける場所に入れてよいか。HOME が分からない
// ときは、HOME の上かどうかを判断できないので入れない（fail closed）。
func treeWritable(tree string, inGit bool, home string, homeKnown bool) bool {
	t := resolvedPath(tree)
	if t == "/" || !homeKnown || home == "" {
		return false
	}
	h := resolvedPath(home)
	if h == "/" || t == h || isUnder(h, t) {
		// HOME そのもの、または HOME を含むフォルダ（/Users など）。
		return false
	}
	if inGit {
		return true
	}
	return isUnder(t, h)
}

// resolvedPath は p の実際の場所（symlink をたどる。たどれなければ Clean したもの）。
func resolvedPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	return abs
}

// isUnder は、p が dir より真に下か（同じ場所は含まない）。
func isUnder(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, "../") && !filepath.IsAbs(rel)
}

// MissingWrite は、書き込んでよいフォルダのうち、無いもの（指定の誤りを知らせるため）。
func MissingWrite(paths []string) []string {
	var out []string
	for _, p := range paths {
		if len(realPaths([]string{p})) == 0 {
			out = append(out, p)
		}
	}
	return out
}

// realPaths は、書き込んでよいフォルダを実際のパスにする（macOS の /tmp → /private/tmp など）。
// 無いフォルダは外す。
func realPaths(paths []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range paths {
		if p == "" {
			continue
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			continue
		}
		if real, err := filepath.EvalSymlinks(abs); err == nil {
			abs = real
		} else {
			continue
		}
		if !seen[abs] {
			seen[abs] = true
			out = append(out, abs)
		}
	}
	return out
}

// lookPath は実行するプログラムの場所。
func lookPath(name string) (string, error) {
	if strings.Contains(name, "/") {
		return name, nil
	}
	return exec.LookPath(name)
}
