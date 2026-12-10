package guard

import (
	"mvdan.cc/sh/v3/syntax"
	"strings"
)

func descriptorTarget(path string) bool {
	if path == "-" {
		return true
	}
	path = strings.TrimSuffix(path, "-")
	if path == "" {
		return false
	}
	for _, r := range path {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// setChangesGuard reports whether a set command weakens the guard's DEBUG
// trap. errtrace (-E) only affects ERR traps and turning functrace on (-T)
// keeps the guard in functions, so both are allowed (2026-11-09: set -E asked
// for approval on every test run). Turning functrace off and the options that
// change how the DEBUG trap itself works still ask.
func setChangesGuard(args []string) bool {
	for n := 0; n < len(args); n++ {
		a := args[n]
		if a == "--" || len(a) < 2 || a[0] != '-' && a[0] != '+' {
			break
		}
		if a == "-o" || a == "+o" {
			if n+1 < len(args) {
				n++
				if optionWeakensGuard(args[n], a[0] == '+') {
					return true
				}
			}
		} else if !strings.HasPrefix(a, "--") && a[0] == '+' && strings.ContainsRune(a[1:], 'T') {
			return true
		}
	}
	return false
}

// setsKeyword は、set の引数が bash の keyword（-k、-o keyword）を有効にするか。keyword を
// 有効にすると、guard の関数の `local 名前=値` が local への環境変数になって変数が作られず、
// 判定が自分自身を呼び続ける（2026-12-10、試験でプロセスが2万を超えて環境が止まった）。
func setsKeyword(args []string) bool {
	for n := 0; n < len(args); n++ {
		a := args[n]
		if a == "--" || len(a) < 2 || a[0] != '-' && a[0] != '+' {
			break
		}
		if a == "-o" || a == "+o" {
			if n+1 < len(args) {
				n++
				if a == "-o" && strings.EqualFold(args[n], "keyword") {
					return true
				}
			}
			continue
		}
		if a[0] == '-' && !strings.HasPrefix(a, "--") && strings.ContainsRune(a[1:], 'k') {
			return true
		}
	}
	return false
}

// optionWeakensGuard reports whether setting (or, with off, clearing) a
// shell option can stop or change the guard's DEBUG trap.
func optionWeakensGuard(option string, off bool) bool {
	name := strings.ToLower(strings.ReplaceAll(option, "_", ""))
	if strings.HasPrefix(name, "no") {
		name, off = strings.TrimPrefix(name, "no"), !off
	}
	switch name {
	case "functrace":
		return off
	case "debugbeforecmd", "extdebug", "localtraps", "localoptions":
		return true
	}
	return false
}

func treeChangesDirectory(tree *syntax.File) bool {
	return countDirectoryChanges(tree) > 0
}

func countDirectoryChanges(tree *syntax.File) int {
	changed := 0
	syntax.Walk(tree, func(node syntax.Node) bool {
		if call, ok := node.(*syntax.CallExpr); ok {
			for _, word := range call.Args {
				name, ok := claudeLiteral(word)
				if !ok {
					break
				}
				if has([]string{"command", "builtin", "-p", "--"}, name) {
					continue
				}
				if has([]string{"cd", "chdir", "pushd", "popd"}, name) {
					changed++
				}
				break
			}
		}
		return true
	})
	return changed
}

// Distinguish interpreter flags from an actual script path or explicit code.
// Unknown option/value grammars stay uncertain rather than treating an option's
// value as the script filename.
func interpreterHasProgram(cmd string, args []string) bool {
	for n := 0; n < len(args); n++ {
		a := args[n]
		if a == "-" {
			return false
		}
		if a == "--" {
			return n+1 < len(args) && args[n+1] != "-"
		}
		if !strings.HasPrefix(a, "-") {
			return true
		}
		if has([]string{"-c", "-e", "--eval", "-m"}, a) || cmd == "node" && a == "-p" {
			return n+1 < len(args)
		}
		if strings.HasPrefix(a, "--eval=") {
			return true
		}
		var takesValue, noValue []string
		switch cmd {
		case "python", "python2", "python3":
			takesValue = []string{"-W", "-X", "--check-hash-based-pycs"}
			noValue = []string{"-u", "-B", "-b", "-bb", "-E", "-I", "-O", "-OO", "-P", "-q", "-s", "-S", "-v", "-x"}
		case "perl":
			takesValue = []string{"-I", "-M", "-m", "-F"}
			noValue = []string{"-w", "-W", "-T", "-n", "-p"}
			if strings.Contains(a[1:], "e") && !strings.HasPrefix(a, "--") {
				return n+1 < len(args)
			}
		case "ruby":
			takesValue = []string{"-I", "-r", "-E"}
			noValue = []string{"-w", "-W0", "-W1", "-W2", "-n", "-p"}
		case "node":
			takesValue = []string{"-r", "--require", "--import", "--input-type"}
			noValue = []string{"--no-warnings", "--enable-source-maps", "--experimental-strip-types"}
		case "osascript":
			takesValue = []string{"-l", "-s"}
			noValue = []string{"-i"}
		case "fish":
			takesValue = []string{"-C", "--init-command"}
			noValue = []string{"--no-config", "-N", "-i", "--interactive"}
		}
		if has(takesValue, a) {
			if n+1 >= len(args) {
				return false
			}
			n++
			continue
		}
		if has(noValue, a) || strings.HasPrefix(a, "--") && strings.Contains(a, "=") {
			continue
		}
		return false
	}
	return false
}
