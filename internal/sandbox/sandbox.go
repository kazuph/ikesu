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
	// Protect は Write の中でも書かせない場所（macOS だけ。Landlock は許す決まりしか書けないため、
	// Linux では守れない）。.git の hooks と config を書き換えると、箱の外で走る git に仕掛けを
	// 残せるため。
	Protect []string
}

// ErrUnsupported は、この OS（またはカーネル）では箱を作れないこと。
var ErrUnsupported = errors.New("この環境では箱（sandbox）を作れません")

// DefaultWrite は、既定で書き込んでよいフォルダ。作業ツリー（cwd を含む git の作業ツリー。
// 無ければ cwd）、git worktree の共有の .git、一時フォルダ、ユーザーのキャッシュ（go build などの
// キャッシュ。箱の中でもビルドと試験を走らせるため）。
func DefaultWrite(cwd string) []string {
	tree := Worktree(cwd)
	out := append([]string{tree}, GitDirs(tree)...)
	out = append(out, os.TempDir())
	if cache, err := os.UserCacheDir(); err == nil {
		out = append(out, cache)
	}
	return out
}

// DefaultProtect は、作業ツリーの .git（と git worktree の .git・共有の .git）の hooks と config。
func DefaultProtect(cwd string) []string {
	tree := Worktree(cwd)
	dirs := GitDirs(tree)
	if fi, err := os.Stat(filepath.Join(tree, ".git")); err == nil && fi.IsDir() {
		dirs = append(dirs, filepath.Join(tree, ".git"))
	}
	var out []string
	for _, d := range dirs {
		out = append(out, filepath.Join(d, "hooks"), filepath.Join(d, "config"))
	}
	return out
}

// GitDirs は、作業ツリーの .git がファイル（git worktree で作った作業ツリー）のとき、その指す
// .git の場所と、共有の .git（commondir）。commit などはそこへ書くため。
func GitDirs(tree string) []string {
	b, err := os.ReadFile(filepath.Join(tree, ".git"))
	if err != nil {
		return nil // .git がフォルダ（作業ツリーの中）か、無い。
	}
	line := strings.TrimSpace(string(b))
	if !strings.HasPrefix(line, "gitdir:") {
		return nil
	}
	dir := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(tree, dir)
	}
	out := []string{filepath.Clean(dir)}
	if c, err := os.ReadFile(filepath.Join(dir, "commondir")); err == nil {
		common := strings.TrimSpace(string(c))
		if !filepath.IsAbs(common) {
			common = filepath.Join(dir, common)
		}
		out = append(out, filepath.Clean(common))
	}
	return out
}

// Worktree は cwd を含む git の作業ツリーの一番上（.git がある場所）。無ければ cwd。
func Worktree(cwd string) string {
	for dir := filepath.Clean(cwd); ; {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return filepath.Clean(cwd)
		}
		dir = parent
	}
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
