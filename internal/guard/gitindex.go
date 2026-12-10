package guard

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// gitIndexEntry は git の index（ステージ）に載った1件。判定には使わず、rm・mv の承認画面に
// 「git で元に戻せるか」を添えるためだけに読む。git コマンドは動かさない（リポジトリの設定の
// フィルターや fsmonitor が guard の中で動くのを避けるため）。
type gitIndexEntry struct {
	ctimeSec, ctimeNsec uint32
	mtimeSec, mtimeNsec uint32
	size                uint32
	mode                uint32
}

// gitIndex は1つのリポジトリの index。paths はリポジトリの根からの / 区切りの相対パス。
type gitIndex struct {
	root    string
	entries map[string]gitIndexEntry
}

var errGitIndexUnsupported = errors.New("git の index を読めません")

// readSmallRegular は path を、ふつうのファイルのときだけ max バイトまで読む。FIFO・デバイス・
// シンボリックリンクは開いたまま待たないよう読まない（O_NONBLOCK・O_NOFOLLOW で開いて確かめる）。
func readSmallRegular(path string, max int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > max {
		return nil, errGitIndexUnsupported
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, errGitIndexUnsupported
	}
	return data, nil
}

// findGitRepo は dir から上へたどって、作業ツリーの根と git ディレクトリを返す。
// .git がファイル（worktree・サブモジュール）なら gitdir: の先をたどる。
func findGitRepo(dir string) (root, gitDir string, ok bool) {
	for d := dir; ; {
		p := filepath.Join(d, ".git")
		if st, err := os.Lstat(p); err == nil {
			if st.IsDir() {
				return d, p, true
			}
			if st.Mode().IsRegular() {
				data, err := readSmallRegular(p, 4096)
				if err == nil {
					line := strings.TrimSpace(string(data))
					if after, found := strings.CutPrefix(line, "gitdir:"); found {
						g := strings.TrimSpace(after)
						if !filepath.IsAbs(g) {
							g = filepath.Join(d, g)
						}
						return d, filepath.Clean(g), true
					}
				}
			}
			return "", "", false
		}
		parent := filepath.Dir(d)
		if parent == d {
			return "", "", false
		}
		d = parent
	}
}

// readGitIndex は gitDir/index を読む（版 2・3・4、SHA-1 と SHA-256）。
// 分割 index（link 拡張）など読めない形や、deadline を過ぎたら errGitIndexUnsupported。
func readGitIndex(root, gitDir string, maxBytes int64, deadline time.Time) (*gitIndex, error) {
	if time.Now().After(deadline) {
		return nil, errGitIndexUnsupported
	}
	data, err := readSmallRegular(filepath.Join(gitDir, "index"), maxBytes)
	if err != nil {
		if os.IsNotExist(err) {
			return &gitIndex{root: root, entries: map[string]gitIndexEntry{}}, nil
		}
		return nil, err
	}
	return parseGitIndex(root, data, hashSize(gitDir), deadline)
}

// commonGitDir は、worktree の git ディレクトリなら共有の git ディレクトリ（commondir の先）を返す。
func commonGitDir(gitDir string) string {
	if data, err := readSmallRegular(filepath.Join(gitDir, "commondir"), 4096); err == nil {
		common := strings.TrimSpace(string(data))
		if !filepath.IsAbs(common) {
			common = filepath.Join(gitDir, common)
		}
		return filepath.Clean(common)
	}
	return gitDir
}

// hashSize は、リポジトリの設定で SHA-256 を使っているなら 32、そうでなければ 20。
func hashSize(gitDir string) int {
	data, err := readSmallRegular(filepath.Join(commonGitDir(gitDir), "config"), 1<<20)
	if err != nil {
		return 20
	}
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && strings.EqualFold(strings.TrimSpace(key), "objectformat") && strings.EqualFold(strings.TrimSpace(value), "sha256") {
			return 32
		}
	}
	return 20
}

// gitOffsetVarint は index 版 4 の、名前の前と共通する長さ（git 独自の可変長の数）を読む。
// 読めない・大きすぎるなら n は 0。
func gitOffsetVarint(data []byte) (value uint64, n int) {
	if len(data) == 0 {
		return 0, 0
	}
	c := data[0]
	n = 1
	value = uint64(c & 0x7f)
	for c&0x80 != 0 {
		if n >= len(data) || n > 8 {
			return 0, 0
		}
		value++
		c = data[n]
		n++
		value = value<<7 | uint64(c&0x7f)
	}
	return value, n
}

func parseGitIndex(root string, data []byte, hash int, deadline time.Time) (*gitIndex, error) {
	if len(data) < 12 || string(data[:4]) != "DIRC" {
		return nil, errGitIndexUnsupported
	}
	version := binary.BigEndian.Uint32(data[4:8])
	if version < 2 || version > 4 {
		return nil, errGitIndexUnsupported
	}
	count := binary.BigEndian.Uint32(data[8:12])
	fixed := 40 + hash + 2
	idx := &gitIndex{root: root, entries: make(map[string]gitIndexEntry, min(int(count), len(data)/fixed))}
	pos := 12
	previous := ""
	for k := range count {
		if k%4096 == 4095 && time.Now().After(deadline) {
			return nil, errGitIndexUnsupported
		}
		start := pos
		if pos+fixed > len(data) {
			return nil, errGitIndexUnsupported
		}
		e := gitIndexEntry{
			ctimeSec:  binary.BigEndian.Uint32(data[pos:]),
			ctimeNsec: binary.BigEndian.Uint32(data[pos+4:]),
			mtimeSec:  binary.BigEndian.Uint32(data[pos+8:]),
			mtimeNsec: binary.BigEndian.Uint32(data[pos+12:]),
			mode:      binary.BigEndian.Uint32(data[pos+24:]),
			size:      binary.BigEndian.Uint32(data[pos+36:]),
		}
		flags := binary.BigEndian.Uint16(data[pos+40+hash:])
		pos += fixed
		if flags&0x4000 != 0 {
			if version < 3 || pos+2 > len(data) {
				return nil, errGitIndexUnsupported
			}
			pos += 2
		}
		var name string
		if version == 4 {
			strip, n := gitOffsetVarint(data[pos:])
			if n == 0 || strip > uint64(len(previous)) {
				return nil, errGitIndexUnsupported
			}
			pos += n
			end := bytes.IndexByte(data[pos:], 0)
			if end < 0 {
				return nil, errGitIndexUnsupported
			}
			name = previous[:len(previous)-int(strip)] + string(data[pos:pos+end])
			pos += end + 1
		} else {
			end := bytes.IndexByte(data[pos:], 0)
			if end < 0 {
				return nil, errGitIndexUnsupported
			}
			name = string(data[pos : pos+end])
			// 名前の後は NUL で 8 バイトの倍数にそろえる（1〜8 個）。
			pos = start + (pos+end-start+8)/8*8
			if pos > len(data) {
				return nil, errGitIndexUnsupported
			}
		}
		previous = name
		// 段（stage）が 0 以外の衝突中の行も、追跡されている印として残す。
		idx.entries[name] = e
	}
	// 分割 index（link）や sparse index（sdir）は、ここに無い行があるので読めないとする。
	for pos+8 <= len(data)-hash {
		sig := string(data[pos : pos+4])
		size := int(binary.BigEndian.Uint32(data[pos+4:]))
		if sig == "link" || sig == "sdir" {
			return nil, errGitIndexUnsupported
		}
		if size < 0 || pos+8+size > len(data) {
			break
		}
		pos += 8 + size
	}
	return idx, nil
}

// gitFileState は、作業ツリーの1つのファイルが git で元に戻せるか。
type gitFileState int

const (
	gitUntracked gitFileState = iota // index に無い（未追跡か無視）。git では戻せない
	gitClean                         // index と大きさ・更新時刻が同じ。git で戻せる
	gitModified                      // index と違う。未コミットの変更は戻せない（ファイル自体は戻せる）
	gitSubmodule                     // サブモジュール（別のリポジトリ）
)

func (idx *gitIndex) state(abs string, info os.FileInfo) gitFileState {
	rel, err := filepath.Rel(idx.root, abs)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return gitUntracked
	}
	e, ok := idx.entries[filepath.ToSlash(rel)]
	if !ok {
		return gitUntracked
	}
	if e.mode&0o170000 == 0o160000 {
		return gitSubmodule
	}
	mtime := info.ModTime()
	if uint32(info.Size()) != e.size || uint32(mtime.Unix()) != e.mtimeSec || e.mtimeNsec != 0 && uint32(mtime.Nanosecond()) != e.mtimeNsec {
		return gitModified
	}
	// 書き換えたあとで更新時刻だけ戻したものも見分けるため、ctime もくらべる（git の既定と同じ）。
	sec, nsec, ok := statCtime(info)
	if !ok || uint32(sec) != e.ctimeSec || e.ctimeNsec != 0 && uint32(nsec) != e.ctimeNsec {
		return gitModified
	}
	return gitClean
}
