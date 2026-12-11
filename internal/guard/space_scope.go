package guard

import (
	"errors"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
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

var timeoutDuration = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?[smhd]?$`)

func delegateInner(cmd string, args []string) ([]string, bool) {
	switch cmd {
	case "timeout":
		for len(args) > 0 && has([]string{"--foreground", "--preserve-status", "--verbose", "-v"}, args[0]) {
			args = args[1:]
		}
		if arg(args, 0) == "--" {
			args = args[1:]
		}
		if !timeoutDuration.MatchString(arg(args, 0)) {
			return nil, false
		}
		return args[1:], false
	case "stdbuf":
		for len(args) > 0 && len(args[0]) >= 2 && strings.HasPrefix(args[0], "-") && strings.ContainsRune("ioe", rune(args[0][1])) {
			if len(args[0]) == 2 {
				if len(args) < 2 {
					return nil, false
				}
				args = args[1:]
			}
			args = args[1:]
		}
	case "arch", "setsid", "ionice":
		// Forms with command-selection or environment-changing options are opaque.
	case "xargs":
		for len(args) > 0 && has([]string{"-0", "-r", "-t", "--null", "--no-run-if-empty", "--verbose"}, args[0]) {
			args = args[1:]
		}
		if arg(args, 0) == "--" {
			args = args[1:]
		}
		return args, true
	}
	if arg(args, 0) == "--" {
		args = args[1:]
	}
	return args, false
}

func safeDelegateCommand(c Config, i Input, args []string, dynamicArgs bool) bool {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") || unresolved(args[0]) || slices.ContainsFunc(args[1:], func(arg string) bool {
		return !(dynamicArgs && arg == "{}") && unresolved(arg)
	}) {
		return false
	}
	child := i
	child.Command, child.Args, child.RawLine = args[0], args[1:], ""
	inner, err := unwrapCommand(child)
	if err != nil || inner.Command != child.Command ||
		has([]string{"env", "command", "exec", "builtin", "nice", "nohup", "time", "direnv", "ikesu", "herdr", "find", "timeout", "stdbuf", "arch", "setsid", "ionice", "xargs"}, filepath.Base(inner.Command)) {
		return false
	}
	if dynamicArgs && !has([]string{"echo", "printf"}, filepath.Base(inner.Command)) {
		// Unknown appended arguments must not become a subcommand or options.
		return false
	}
	name := filepath.Base(inner.Command)
	if has([]string{"sh", "bash", "dash", "zsh", "ksh", "fish", "python", "python2", "python3", "perl", "ruby", "node", "osascript", "rmdir", "trash", "rimraf"}, name) {
		return false
	}
	if name == "rm" || name == "mv" {
		if _, ok := destructiveSpaceArgs(inner, name); !ok {
			return false
		}
	}
	return classifyRules(c, inner).Decision == "allow"
}

func delegateGrant(c Config, i Input, cmd string) bool {
	if i.Unresolved || i.UnresolvedArg {
		return false
	}
	if cmd != "find" {
		args, dynamic := delegateInner(cmd, i.Args)
		return safeDelegateCommand(c, i, args, dynamic)
	}
	found := false
	for n := 0; n < len(i.Args); n++ {
		switch i.Args[n] {
		case "-exec":
			start := n + 1
			for n++; n < len(i.Args) && !has([]string{";", "+"}, i.Args[n]); n++ {
			}
			if n == len(i.Args) || !safeDelegateCommand(c, i, i.Args[start:n], has(i.Args[start:n], "{}")) {
				return false
			}
			found = true
		case "-execdir", "-ok", "-okdir", "-delete", "-fprint", "-fprint0", "-fprintf", "-fls":
			return false
		}
	}
	return found
}
