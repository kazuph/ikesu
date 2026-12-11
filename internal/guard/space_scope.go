package guard

import (
	"errors"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/kazuph/ikesu/internal/api"
)

func (v Verdict) withGrantClass(class string) Verdict {
	if api.GuardGrantClass(class) {
		v.GrantClass = class
	}
	return v
}

func guardPathCase(path string) string {
	if runtime.GOOS == "darwin" {
		return strings.ToLower(path)
	}
	return path
}

func pathWithin(root, path string) bool {
	root, path = guardPathCase(root), guardPathCase(path)
	return root != "" && (root == path || strings.HasPrefix(path, strings.TrimRight(root, "/")+"/"))
}

// pathRelative also checks each existing ancestor's identity. On APFS the
// same directory can be reached through a firmlink without any symlink.
func pathRelative(root, path string) (string, bool) {
	root, path = filepath.Clean(root), filepath.Clean(path)
	if pathWithin(root, path) {
		if guardPathCase(root) == guardPathCase(path) {
			return ".", true
		}
		return strings.TrimPrefix(guardPathCase(path), strings.TrimRight(guardPathCase(root), "/")+"/"), true
	}
	info, err := os.Stat(root)
	if err != nil {
		info, err = os.Lstat(root)
	}
	if err != nil {
		return "", false
	}
	for dir := path; ; dir = filepath.Dir(dir) {
		entry, err := os.Stat(dir)
		if err != nil {
			entry, err = os.Lstat(dir)
		}
		if err == nil && os.SameFile(info, entry) {
			rel, err := filepath.Rel(dir, path)
			return rel, err == nil
		}
		if filepath.Dir(dir) == dir {
			return "", false
		}
	}
}

func relatedPaths(a, b string) bool {
	if _, ok := pathRelative(a, b); ok {
		return true
	}
	_, ok := pathRelative(b, a)
	return ok
}

// spacePath keeps the lexical path too: moving a link inside protected state
// changes protected state even if its referent is elsewhere.
func spacePath(i Input, operand string) bool {
	if unresolved(operand) || !filepath.IsAbs(operand) && (i.Cwd == "" || i.CwdUncertain) {
		return false
	}
	abs := operand
	if !filepath.IsAbs(abs) {
		abs = i.Cwd + "/" + abs
	}
	resolved, ok := spacePhysical(abs)
	if !ok {
		return false
	}
	home := i.Env["HOME"]
	if !filepath.IsAbs(home) {
		return false
	}
	homes := []string{guardPhysical(home)}
	if account, err := user.Current(); err == nil && filepath.IsAbs(account.HomeDir) {
		homes = append(homes, guardPhysical(account.HomeDir))
	}
	for _, path := range []string{filepath.Clean(abs), resolved} {
		if pathWithin("/System/Volumes", path) || guardPath(i, path) {
			return false
		}
		for _, home := range homes {
			rel, inside := pathRelative(home, path)
			if _, above := pathRelative(path, home); above || inside && strings.HasPrefix(rel, ".") ||
				relatedPaths(filepath.Join(home, "Library", "LaunchAgents"), path) {
				return false
			}
		}
		for _, root := range []string{i.stateRoot, api.StateDir(), guardDirectory(i),
			filepath.Join(home, ".config/ikesu"), filepath.Join(home, ".local/state/ikesu"),
			filepath.Join(home, ".local/share/ikesu"), filepath.Join(home, ".local/lib/ikesu")} {
			if root == "" {
				continue
			}
			resolved := guardPhysical(root)
			if relatedPaths(resolved, path) {
				return false
			}
		}
		if strings.Contains(strings.ToLower(path)+"/", "/.git/") || removalGitRoot(path) {
			return false
		}
	}
	return true
}

func spacePhysical(path string) (string, bool) {
	physical, err := filepath.EvalSymlinks(path)
	if err == nil {
		return physical, true
	}
	// A new destination can be checked through its existing parent. A
	// dangling link, inaccessible path, or unresolved '..' cannot be checked.
	if !os.IsNotExist(err) || strings.Contains("/"+path+"/", "/../") {
		return "", false
	}
	clean := filepath.Clean(path)
	if _, err := os.Lstat(clean); !os.IsNotExist(err) || clean == filepath.Dir(clean) {
		return "", false
	}
	parent, ok := spacePhysical(filepath.Dir(clean))
	return filepath.Join(parent, filepath.Base(clean)), ok
}

func spaceTargets(i Input, operand string) ([]string, bool) {
	if strings.HasPrefix(operand, "=") || !filepath.IsAbs(operand) && (i.Cwd == "" || i.CwdUncertain || i.spaceMultiCommand) {
		return nil, false
	}
	// Shells differ on globstar and extended patterns.
	if strings.ContainsAny(operand, "${`~") || strings.Contains(operand, "**") || strings.Contains(operand, "(") || strings.Contains(operand, "[!") {
		return nil, false
	}
	targets, ok := expandRemovalArg(i, operand)
	if !ok {
		return nil, false
	}
	for _, target := range targets {
		if !spacePath(i, target) {
			return nil, false
		}
	}
	return targets, true
}

func destructiveSpaceArgs(i Input, class string) ([]string, bool) {
	if i.Unresolved || i.UnresolvedArg || i.scriptBody {
		return nil, false
	}
	if class == "rm" {
		opts, _, operands := impactOperands(i.Args, nil, rmLongs)
		if len(operands) == 0 {
			return nil, false
		}
		var expanded []string
		count := 0
		deadline := time.Now().Add(impactBudget)
		for _, operand := range operands {
			targets, ok := spaceTargets(i, operand)
			if !ok {
				return nil, false
			}
			if hasOption(opts, "-r", "-R", "--recursive") {
				for _, target := range targets {
					if !spaceDirectory(i.impactPath(target), strings.HasSuffix(target, "/"), deadline, &count) {
						return nil, false
					}
				}
			}
			expanded = append(expanded, targets...)
		}
		return append(append(opts, "--"), expanded...), true
	}
	sources, dest, explicit, noFollow, ok := moveOperands(i.Args)
	if !ok {
		return nil, false
	}
	dests, ok := spaceTargets(i, dest)
	if !ok || len(dests) != 1 {
		return nil, false
	}
	dest = dests[0]
	stat := os.Stat
	if noFollow && !strings.HasSuffix(dest, "/") {
		stat = os.Lstat
	}
	info, err := stat(i.impactPath(dest))
	intoDir := err == nil && info.IsDir()
	if !intoDir && (explicit || err != nil && !os.IsNotExist(err)) {
		return nil, false
	}
	var expanded []string
	count := 0
	deadline := time.Now().Add(impactBudget)
	for _, source := range sources {
		targets, ok := spaceTargets(i, source)
		if !ok {
			return nil, false
		}
		for _, target := range targets {
			if !spaceDirectory(i.impactPath(target), strings.HasSuffix(target, "/"), deadline, &count) ||
				intoDir && !spacePath(i, filepath.Join(dest, filepath.Base(target))) {
				return nil, false
			}
		}
		expanded = append(expanded, targets...)
	}
	if !intoDir && len(expanded) != 1 {
		return nil, false
	}
	opts, values, _ := impactOperands(i.Args, map[string]string{"t": "t", "--target-directory": "t", "S": "S", "--suffix": "S"}, mvLongs)
	if noFollow {
		// BSD -h moves the symlink itself. The existing impact helper uses
		// this option to decide whether the destination is a directory.
		opts = append(opts, "-h")
	}
	if suffix, ok := values["S"]; ok {
		opts = append(opts, "-S", suffix)
	}
	return append(append(opts, "--"), append(expanded, dest)...), true
}

var errSpaceDirectory = errors.New("directory contents cannot be granted")

func spaceDirectory(path string, follow bool, deadline time.Time, entries *int) bool {
	if follow {
		resolved, ok := spacePhysical(path)
		if !ok {
			return false
		}
		path = resolved
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return os.IsNotExist(err) || err == nil
	}
	return filepath.WalkDir(path, func(_ string, entry fs.DirEntry, err error) error {
		*entries++
		if err != nil || *entries > impactMaxEntries || time.Now().After(deadline) || strings.EqualFold(entry.Name(), ".git") {
			return errSpaceDirectory
		}
		return nil
	}) == nil && *entries <= impactMaxEntries && time.Now().Before(deadline)
}
