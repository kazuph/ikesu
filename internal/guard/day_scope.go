package guard

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strings"
)

// errDayScope は、1日許可を書いてはいけない広すぎるフォルダ（/・HOME・その上など）。
var errDayScope = errors.New("1日許可の範囲が広すぎます（/・HOME・その上のフォルダ・共有の一時フォルダには1日許可を書きません）")

// DayScopeAllowed は、dir に1日許可（day:dir。その下の木の全部に効く）を書いてよいか（BUG-5、
// 2026-12-14）。1日許可は規則にも AI にもよらず、そのフォルダの下の L1/L2 の確認を全部通すので、
// 次のフォルダには書かない・書いてあっても効かせない（fail closed）。
//   - 相対パス・空・解決できないもの
//   - "/" と、"/" の直下（/tmp・/opt・/Users・/Volumes など）
//   - HOME（環境変数とアカウントの両方）と、その上のフォルダ
//   - 共有の一時フォルダそのもの（/tmp・/private/tmp・/var/tmp・TMPDIR）
func DayScopeAllowed(dir string) bool {
	if dir == "" || !filepath.IsAbs(dir) {
		return false
	}
	clean := filepath.Clean(dir)
	real, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return false
	}
	for _, p := range []string{clean, real} {
		if p == "/" || filepath.Dir(p) == "/" {
			return false
		}
	}
	var forbidden []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		forbidden = append(forbidden, home)
	}
	if u, err := user.Current(); err == nil && u.HomeDir != "" {
		forbidden = append(forbidden, u.HomeDir)
	}
	for _, home := range forbidden {
		for _, h := range []string{filepath.Clean(home), physical(home)} {
			if !filepath.IsAbs(h) {
				return false
			}
			if within(h, clean) || within(h, real) {
				// HOME が dir と同じか、dir の下にある（dir は HOME そのものか、その上）。
				return false
			}
		}
	}
	for _, shared := range []string{"/tmp", "/private/tmp", "/var/tmp", "/private/var/tmp", os.Getenv("TMPDIR"), os.TempDir()} {
		if shared == "" || !filepath.IsAbs(shared) {
			continue
		}
		if s := filepath.Clean(shared); s == clean || s == real || physical(s) == real {
			return false
		}
	}
	return true
}

// within は、p が dir と同じか、dir の下か。
func within(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../") && !filepath.IsAbs(rel)
}

// dayKeyAllowed は、鍵が day: の鍵なら、その範囲に1日許可を書いてよいか。ほかの鍵は true。
func dayKeyAllowed(k string) bool {
	dir, ok := strings.CutPrefix(k, "day:")
	return !ok || DayScopeAllowed(dir)
}
