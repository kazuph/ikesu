package guard

import (
	"bufio"
	"fmt"
	"github.com/kazuph/ikesu/internal/childenv"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func regularFile(p string) bool { st, e := os.Stat(p); return e == nil && st.Mode().IsRegular() }
func validApproval(f, k string, now time.Time) bool {
	if k == "" {
		return false
	}
	b, e := os.ReadFile(f)
	if e != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		v := strings.Split(line, "\t")
		if len(v) != 2 {
			continue
		}
		expiry, e := strconv.ParseInt(v[1], 10, 64)
		if e == nil && approvalKeyMatches(v[0], k) && expiry > now.Unix() {
			return true
		}
	}
	return false
}

// Day grants follow the physical directory tree, never a textual prefix or
// repository membership. Other approval keys retain exact matching.
func approvalKeyMatches(saved, requested string) bool {
	if !strings.HasPrefix(requested, "day:") {
		return saved == requested
	}
	if !strings.HasPrefix(saved, "day:") {
		return false
	}
	// 広すぎる範囲（/・HOME など）の1日許可は、書いてあっても効かせない（BUG-5）。
	if !dayKeyAllowed(saved) {
		return false
	}
	root, err := filepath.EvalSymlinks(strings.TrimPrefix(saved, "day:"))
	if err != nil || !filepath.IsAbs(root) {
		return false
	}
	cwd, err := filepath.EvalSymlinks(strings.TrimPrefix(requested, "day:"))
	if err != nil || !filepath.IsAbs(cwd) {
		return false
	}
	relative, err := filepath.Rel(root, cwd)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func WriteApproval(f, k string, expiry time.Time) error {
	return editApproval(f, k, &expiry)
}

// RemoveApproval は鍵 k の許可を消す（同じ鍵の行だけ。ほかの鍵や親のフォルダーの1日許可は残す）。
func RemoveApproval(f, k string) error {
	if _, e := os.Stat(f); os.IsNotExist(e) {
		return nil
	}
	return editApproval(f, k, nil)
}

// editApproval は、期限切れと鍵 k の行を除いて書き直す。expiry があれば k を書き足す。
func editApproval(f, k string, expiry *time.Time) error {
	if k == "" {
		return nil
	}
	if expiry != nil && !dayKeyAllowed(k) {
		return errDayScope
	}
	if e := os.MkdirAll(filepath.Dir(f), 0700); e != nil {
		return e
	}
	lock, e := os.OpenFile(f+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return e
	}
	defer lock.Close()
	if e = unix.Flock(int(lock.Fd()), unix.LOCK_EX); e != nil {
		return e
	}
	defer unix.Flock(int(lock.Fd()), unix.LOCK_UN)
	lines := []string{}
	if old, e := os.Open(f); e == nil {
		s := bufio.NewScanner(old)
		for s.Scan() {
			v := strings.Split(s.Text(), "\t")
			if len(v) == 2 {
				n, e := strconv.ParseInt(v[1], 10, 64)
				if e == nil && n > time.Now().Unix() && v[0] != k {
					lines = append(lines, s.Text())
				}
			}
		}
		e = s.Err()
		old.Close()
		if e != nil {
			return e
		}
	} else if !os.IsNotExist(e) {
		return e
	}
	if expiry != nil {
		lines = append(lines, fmt.Sprintf("%s\t%d", k, expiry.Unix()))
	}
	tmp, e := os.CreateTemp(filepath.Dir(f), ".guard-approval-")
	if e != nil {
		return e
	}
	defer os.Remove(tmp.Name())
	if e = tmp.Chmod(0600); e == nil {
		_, e = tmp.WriteString(strings.Join(lines, "\n") + "\n")
	}
	ce := tmp.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	return os.Rename(tmp.Name(), f)
}
func environment(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	return out
}
func Resolve(cmd string, env []string) (string, error) {
	m := EnvMap(env)
	if strings.Contains(cmd, "/") {
		if childenv.IsGuardShimDirectory(filepath.Dir(cmd), env) || isForwardingShim(cmd) {
			return "", fmt.Errorf("refusing to execute guard shim: %s", cmd)
		}
		if executable(cmd) {
			return cmd, nil
		}
		return "", fmt.Errorf("command is not executable: %s", cmd)
	}
	rejectedShim := false
	for _, d := range strings.Split(m["PATH"], string(os.PathListSeparator)) {
		if m["IKESU_GUARD_BIN"] != "" && physical(d) == physical(m["IKESU_GUARD_BIN"]) {
			continue
		}
		if d == "" {
			d = "."
		}
		if childenv.IsGuardShimDirectory(d, env) {
			continue
		}
		p := filepath.Join(d, cmd)
		if executable(p) {
			if isForwardingShim(p) {
				rejectedShim = true
				continue
			}
			return p, nil
		}
	}
	if rejectedShim {
		return "", fmt.Errorf("refusing to execute guard shim: no real command found for %s", cmd)
	}
	return "", fmt.Errorf("command not found: %s", cmd)
}
func executable(p string) bool {
	st, e := os.Stat(p)
	return e == nil && !st.IsDir() && st.Mode()&0111 != 0
}
func EnvMap(env []string) map[string]string {
	m := map[string]string{}
	for _, v := range env {
		k, s, ok := strings.Cut(v, "=")

		if ok {
			m[k] = s
		}
	}
	return m
}

// 一時許可・1日許可の置き場所と長さ。コマンドの環境変数からは取らない。置き場所は guard の
// 状態のフォルダの下で、AI が書こうとすると guard-boundary の確認（L3）になる。
const tempApprovalDuration = 180 * time.Second

func tempApprovalFile(root string) string { return filepath.Join(root, "guard", "temp-approvals") }

// applyGrants は、承認済みの一時許可・1日許可が残っている ask を allow にする。
func applyGrants(root string, v Verdict, now time.Time) Verdict {
	if v.Decision != "ask" {
		return v
	}
	keys := v.GrantKeys
	if len(keys) == 0 {
		keys = []grantKey{{v.TempKey, v.DayKey}}
	}
	f := tempApprovalFile(root)
	by := ""
	for _, k := range keys {
		// 鍵の無いコマンドには許可を当てられない。行の中の ask は全部に有効な許可が要る。
		switch {
		case k.Temp == "":
			return v
		case validApproval(f, k.Day, now):
			if by == "" {
				by = "day"
			}
		case validApproval(f, k.Temp, now):
			by = "temporary"
		default:
			return v
		}
	}
	v.Decision, v.Suppressed, v.AllowedBy = "allow", by, by
	return v
}

// RecordDayApproval stores a "1日許可" for cwd until the next local
// midnight. The server calls it when the answer arrives, so the approval
// holds even when the command that asked was gone by then (2026-11-09: test
// processes that asked were killed before they could store it, and the same
// question kept coming back). root is the guard state root (api.StateDir()).
// added は、このフォルダーの1日許可（同じ鍵）がまだ無く、新しく書いたとき true。
func RecordDayApproval(root, cwd string) (added bool, err error) {
	if cwd == "" || root == "" {
		return false, nil
	}
	if !DayScopeAllowed(cwd) {
		return false, errDayScope
	}
	now := time.Now()
	f, k := tempApprovalFile(root), "day:"+physical(cwd)
	added = !exactApproval(f, k, now)
	return added, WriteApproval(f, k, time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location()))
}

// RevokeDayApproval は、RecordDayApproval が書いた cwd の1日許可を消す（承認のあとで中身が
// 変わり、その承認を無効にするとき）。
func RevokeDayApproval(root, cwd string) error {
	if cwd == "" || root == "" {
		return nil
	}
	return RemoveApproval(tempApprovalFile(root), "day:"+physical(cwd))
}

// exactApproval は、鍵 k と同じ鍵の有効な許可があるか（親のフォルダーの1日許可は数えない）。
func exactApproval(f, k string, now time.Time) bool {
	b, e := os.ReadFile(f)
	if e != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		v := strings.Split(line, "\t")
		if len(v) != 2 || v[0] != k {
			continue
		}
		if expiry, e := strconv.ParseInt(v[1], 10, 64); e == nil && expiry > now.Unix() {
			return true
		}
	}
	return false
}
