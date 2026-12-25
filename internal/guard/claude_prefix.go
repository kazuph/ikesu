package guard

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

const claudeBootstrap = `source IKESU_SNAPSHOT 2>/dev/null || true && { shopt -u extglob || setopt NO_EXTENDED_GLOB NO_BARE_GLOB_QUAL; } >/dev/null 2>&1 || true && { \builtin unalias -- 'unsetenv'; \builtin unset -f -- 'unsetenv'; } >/dev/null 2>&1 || true && eval IKESU_PAYLOAD < /dev/null && pwd -P >| IKESU_CWD`
const claudeBashTooOld = `{ case "${BASH_VERSINFO-}" in '2'|'3') \builtin printf '%s\n' '__CLAUDE_CODE_DID_NOT_RUN_BASH_TOO_OLD='"${BASH_VERSION-}" >&2; \builtin exit 126; \exit 126;; esac; } && `
const claudeGitBody = "if ! 'typeset' -f 'git' >/dev/null 2>&1 && ! 'alias' 'git' >/dev/null 2>&1 && ( 'eval' 'function git { '\\''local'\\'' _cc_skip= _cc_word; for _cc_word in ${1+\"$@\"}; do if [ -n \"$_cc_skip\" ]; then _cc_skip=; continue; fi; case \"$_cc_word\" in -C|-c|--attr-source|--shallow-file|--git-dir|--separate-git-dir|--work-tree|--namespace|--super-prefix|--config-env) _cc_skip=1 ;; -*) ;; grep) '\\''/usr/bin/env'\\'' LC_ALL=C '\\''git'\\'' ${1+\"$@\"}; '\\''return'\\'' ;; *) break ;; esac; done; '\\''command'\\'' '\\''git'\\'' ${1+\"$@\"}; }' ) >/dev/null 2>&1; then 'eval' 'function git { '\\''local'\\'' _cc_skip= _cc_word; for _cc_word in ${1+\"$@\"}; do if [ -n \"$_cc_skip\" ]; then _cc_skip=; continue; fi; case \"$_cc_word\" in -C|-c|--attr-source|--shallow-file|--git-dir|--separate-git-dir|--work-tree|--namespace|--super-prefix|--config-env) _cc_skip=1 ;; -*) ;; grep) '\\''/usr/bin/env'\\'' LC_ALL=C '\\''git'\\'' ${1+\"$@\"}; '\\''return'\\'' ;; *) break ;; esac; done; '\\''command'\\'' '\\''git'\\'' ${1+\"$@\"}; }'; fi"
const claudeGitBlock = `{ 'eval' 'if ! '\''typeset'\'' -f '\''git'\'' >/dev/null 2>&1 && ! '\''alias'\'' '\''git'\'' >/dev/null 2>&1 && ( '\''eval'\'' '\''function git { '\''\'\'''\''local'\''\'\'''\'' _cc_skip= _cc_word; for _cc_word in ${1+"$@"}; do if [ -n "$_cc_skip" ]; then _cc_skip=; continue; fi; case "$_cc_word" in -C|-c|--attr-source|--shallow-file|--git-dir|--separate-git-dir|--work-tree|--namespace|--super-prefix|--config-env) _cc_skip=1 ;; -*) ;; grep) '\''\'\'''\''/usr/bin/env'\''\'\'''\'' LC_ALL=C '\''\'\'''\''git'\''\'\'''\'' ${1+"$@"}; '\''\'\'''\''return'\''\'\'''\'' ;; *) break ;; esac; done; '\''\'\'''\''command'\''\'\'''\'' '\''\'\'''\''git'\''\'\'''\'' ${1+"$@"}; }'\'' ) >/dev/null 2>&1; then '\''eval'\'' '\''function git { '\''\'\'''\''local'\''\'\'''\'' _cc_skip= _cc_word; for _cc_word in ${1+"$@"}; do if [ -n "$_cc_skip" ]; then _cc_skip=; continue; fi; case "$_cc_word" in -C|-c|--attr-source|--shallow-file|--git-dir|--separate-git-dir|--work-tree|--namespace|--super-prefix|--config-env) _cc_skip=1 ;; -*) ;; grep) '\''\'\'''\''/usr/bin/env'\''\'\'''\'' LC_ALL=C '\''\'\'''\''git'\''\'\'''\'' ${1+"$@"}; '\''\'\'''\''return'\''\'\'''\'' ;; *) break ;; esac; done; '\''\'\'''\''command'\''\'\'''\'' '\''\'\'''\''git'\''\'\'''\'' ${1+"$@"}; }'\''; fi' 2>/dev/null || 'true'; } && `

// claudeReturnTo is the text Claude Code puts before the shell prefix call to go
// back to the folder of its last command (observed 2026-12-25). It is compared
// as a whole and changes nothing but the working directory.
const claudeReturnTo = `${BASH_VERSINFO+false}${ZSH_VERSION+false} || { \builtin [ "$PWD" = "${__CLAUDE_CC_RETURN_TO-}" ] || \builtin [ ! -d "${__CLAUDE_CC_RETURN_TO-}" ] || \builtin cd -P -- "$__CLAUDE_CC_RETURN_TO" >/dev/null || \builtin exit 126; \builtin unset -v __CLAUDE_CC_RETURN_TO; }; `

// claudeRmGuard is the block Claude Code 2.1.358 adds to put its own rm wrapper
// first on PATH (observed 2026-12-25). IKESU_RM_DIR is <config>/rm-guard/<id>.
const claudeRmGuard = `{ { \builtin test -x IKESU_RM_DIR/rm && PATH="/bin:${PATH-}" IKESU_RM_DIR/rm -f >/dev/null && \builtin test -x /bin/sh && \builtin export PATH=IKESU_RM_DIR"${PATH:+:$PATH}" && \builtin shopt -s checkhash; } 2>/dev/null || :; }`

const claudeWhich = `{ \builtin unalias -- 'which'; \builtin unset -f -- 'which'; } >/dev/null 2>&1 || true && `

var claudeShellOptionBlocks = []string{
	`{ shopt -u extglob || setopt NO_EXTENDED_GLOB NO_BARE_GLOB_QUAL; }`,
	`{ \builtin shopt -u extglob || \builtin setopt NO_EXTENDED_GLOB NO_BARE_GLOB_QUAL NO_BRACE_CCL NO_MAGIC_EQUAL_SUBST; }`,
	`{ \builtin shopt -u extglob || \builtin setopt NO_EXTENDED_GLOB NO_BARE_GLOB_QUAL NO_BRACE_CCL NO_MAGIC_EQUAL_SUBST NO_EQUALS; }`,
	// Claude Code added NO_RC_QUOTES (observed 2026-11-25).
	`{ \builtin shopt -u extglob || \builtin setopt NO_EXTENDED_GLOB NO_BARE_GLOB_QUAL NO_BRACE_CCL NO_MAGIC_EQUAL_SUBST NO_RC_QUOTES NO_EQUALS; }`,
	// Claude Code 2.1.340 added failglob to shopt -u (observed 2026-12-09).
	`{ \builtin shopt -u extglob failglob || \builtin setopt NO_EXTENDED_GLOB NO_BARE_GLOB_QUAL NO_BRACE_CCL NO_MAGIC_EQUAL_SUBST NO_RC_QUOTES NO_EQUALS; }`,
}

var (
	claudeCanonicalOnce sync.Once
	claudeCanonicalSet  map[string]bool
)

func canonicalClaudeBootstraps() map[string]bool {
	claudeCanonicalOnce.Do(func() {
		set := map[string]bool{}
		printer := syntax.NewPrinter(syntax.SingleLine(true))
		for _, withSource := range []bool{false, true} {
			for _, withBashTooOld := range []bool{false, true} {
				for _, optBlock := range claudeShellOptionBlocks {
					for _, withWhich := range []bool{false, true} {
						for _, withGit := range []bool{false, true} {
							for _, tail := range []struct{ rmGuard, devNull bool }{{false, true}, {false, false}, {true, true}, {true, false}} {
								var b strings.Builder
								if withSource {
									b.WriteString("source IKESU_SNAPSHOT 2>/dev/null || true && ")
								}
								if withBashTooOld {
									b.WriteString(claudeBashTooOld)
								}
								b.WriteString(optBlock)
								b.WriteString(` >/dev/null 2>&1 || true && `)
								if withWhich {
									b.WriteString(claudeWhich)
								}
								b.WriteString(`{ \builtin unalias -- 'unsetenv'; \builtin unset -f -- 'unsetenv'; } >/dev/null 2>&1 || true && `)
								if withGit {
									b.WriteString(claudeGitBlock)
								}
								if tail.rmGuard {
									b.WriteString("IKESU_RM_GUARD && ")
								}
								b.WriteString("eval IKESU_PAYLOAD")
								if tail.devNull {
									b.WriteString(" < /dev/null")
								}
								b.WriteString(" && pwd -P >| IKESU_CWD")
								expected, err := syntax.NewParser().Parse(strings.NewReader(b.String()), "expected")
								if err != nil {
									continue
								}
								var want bytes.Buffer
								if printer.Print(&want, expected) == nil {
									set[want.String()] = true
								}
							}
						}
					}
				}
			}
		}
		claudeCanonicalSet = set
	})
	return claudeCanonicalSet
}

// ClaudePrefixLine recognizes only the observed Claude bootstrap. Everything
// else retains the ordinary whole-line policy, including unknown source/eval.
func ClaudePrefixLine(i Input, line string) string {
	tree, err := syntax.NewParser().Parse(strings.NewReader(line), "claude prefix")
	if err != nil {
		return line
	}
	config := i.Env["CLAUDE_CONFIG_DIR"]
	if config == "" {
		config = filepath.Join(i.Env["HOME"], ".claude")
	}
	if !foldClaudeRmGuard(tree, line, config) {
		return line
	}
	var snapshot, payload, cwd string
	counts := map[string]int{}
	syntax.Walk(tree, func(n syntax.Node) bool {
		stmt, ok := n.(*syntax.Stmt)
		if !ok {
			return true
		}
		call, ok := stmt.Cmd.(*syntax.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		name, ok := claudeLiteral(call.Args[0])
		if !ok {
			return true
		}
		switch name {
		case "source", "eval":
			if len(call.Args) != 2 {
				return true
			}
			value, ok := claudeLiteral(call.Args[1])
			if !ok {
				return true
			}
			if name == "eval" && value == claudeGitBody {
				return true
			}
			counts[name]++
			if name == "source" {
				snapshot = value
				call.Args[1] = claudeWord("IKESU_SNAPSHOT")
			} else {
				payload = value
				call.Args[1] = claudeWord("IKESU_PAYLOAD")
			}
		case "pwd":
			counts[name]++
			if len(stmt.Redirs) != 1 {
				return true
			}
			value, ok := claudeLiteral(stmt.Redirs[0].Word)
			if !ok {
				return true
			}
			cwd = value
			stmt.Redirs[0].Word = claudeWord("IKESU_CWD")
		}
		return true
	})
	if counts["source"] > 1 || counts["eval"] != 1 || counts["pwd"] != 1 {
		return line
	}
	if counts["source"] == 1 && (!filepath.IsAbs(config) || filepath.Dir(snapshot) != filepath.Join(config, "shell-snapshots") || !strings.HasPrefix(filepath.Base(snapshot), "snapshot-zsh-") || !strings.HasSuffix(snapshot, ".sh")) {
		return line
	}
	if !has([]string{"/tmp", "/private/tmp"}, filepath.Dir(cwd)) || !strings.HasPrefix(filepath.Base(cwd), "claude-") || !strings.HasSuffix(cwd, "-cwd") {
		return line
	}
	var got bytes.Buffer
	// The payload has been replaced; ignore its original line positions when
	// comparing the remaining bootstrap syntax.
	printer := syntax.NewPrinter(syntax.SingleLine(true))
	if printer.Print(&got, tree) != nil {
		return line
	}
	if canonicalClaudeBootstraps()[got.String()] {
		return payload
	}
	return line
}

// foldClaudeRmGuard replaces the top-level claudeRmGuard block of the bootstrap
// with the IKESU_RM_GUARD placeholder the canonical forms use. It reports false
// when the line cannot be a known bootstrap: the placeholder is already there,
// or the block appears twice.
func foldClaudeRmGuard(tree *syntax.File, line, config string) bool {
	found, valid := 0, true
	syntax.Walk(tree, func(n syntax.Node) bool {
		stmt, ok := n.(*syntax.Stmt)
		if !ok {
			return true
		}
		if call, ok := stmt.Cmd.(*syntax.CallExpr); ok && len(call.Args) > 0 && call.Args[0].Lit() == "IKESU_RM_GUARD" {
			valid = false
		}
		if _, ok := stmt.Cmd.(*syntax.Block); !ok || !claudeRmGuardBlock(line[stmt.Pos().Offset():stmt.End().Offset()], config) {
			return true
		}
		found++
		stmt.Cmd = &syntax.CallExpr{Args: []*syntax.Word{claudeWord("IKESU_RM_GUARD")}}
		return false
	})
	return valid && found <= 1
}

// claudeRmGuardBlock reports whether text is exactly claudeRmGuard for a folder
// <config>/rm-guard/<32 hex digits> that holds nothing but rm. The folder goes
// first on PATH, so any other file there could stand in for a judged command.
// A missing folder is fine: the block then leaves PATH alone.
func claudeRmGuardBlock(text, config string) bool {
	_, rest, ok := strings.Cut(text, "test -x ")
	if !ok {
		return false
	}
	file, _, ok := strings.Cut(rest, " ")
	dir, isRm := strings.CutSuffix(file, "/rm")
	id := filepath.Base(dir)
	// dir is raw shell text: only the one plain spelling of the folder will do,
	// since "$(cmd)/.." would run cmd and still name the same folder.
	if !ok || !isRm || !claudeRmGuardID(id) || dir != filepath.Join(config, "rm-guard", id) || !plainShellPath(dir) {
		return false
	}
	if text != strings.ReplaceAll(claudeRmGuard, "IKESU_RM_DIR", dir) {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return os.IsNotExist(err)
	}
	for _, entry := range entries {
		if entry.Name() != "rm" || !entry.Type().IsRegular() {
			return false
		}
	}
	return true
}

// plainShellPath reports an absolute path that a shell reads as is, unquoted.
func plainShellPath(path string) bool {
	return filepath.IsAbs(path) && strings.IndexFunc(path, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-", r))
	}) < 0
}

func claudeRmGuardID(id string) bool {
	return len(id) == 32 && strings.Trim(id, "0123456789abcdef") == ""
}

func paneClaudePrefix(i Input) (string, bool) {
	m, active, e := ReadMarker(i)
	if e != nil || !active || !m.Policy.Active() || m.Agent != "claude" {
		return "", false
	}
	a, e := entryAssets(i)
	if e != nil || m.Policy == nil {
		return "", false
	}
	a.Config = *m.Policy
	a.meta = m
	if m.OutsidePane {
		a.meta.Pane = i.Env["IKESU_PANE_ID"]
	}
	shell, e := a.privateShell(false)
	if e != nil {
		return "", false
	}
	defer shell.close()
	unlock, e := shell.lock(false)
	if e != nil {
		return "", false
	}
	defer unlock()
	_, dir, g, e := loadGeneration(shell)
	if e != nil {
		return "", false
	}
	defer dir.close()
	a.native = g.Native
	if !a.generationMatches(dir, g, true) {
		return "", false
	}
	a.Executable = g.Executable
	// Verify the stable `ikesu` symlink invoked by claude-prefix points to
	// current/ikesu and resolves to the same binary as the verified generation.
	stableLink, e := shell.readlink("ikesu")
	if e != nil || stableLink != filepath.Join("current", "ikesu") {
		return "", false
	}
	stableInfo, e := os.Stat(filepath.Join(shell.path, "ikesu"))
	if e != nil {
		return "", false
	}
	genInfo, e := os.Stat(filepath.Join(dir.path, "ikesu"))
	if e != nil || !os.SameFile(stableInfo, genInfo) {
		return "", false
	}
	// Verify claude-prefix via the private shell directory FD under the shared
	// generation lock: regular file, owned by current euid, mode 0700, exact content.
	data, e := shell.read("claude-prefix")
	if e != nil || string(data) != a.claudePrefixScript() {
		return "", false
	}
	var st unix.Stat_t
	if e := unix.Fstatat(shell.fd(), "claude-prefix", &st, unix.AT_SYMLINK_NOFOLLOW); e != nil {
		return "", false
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || int(st.Uid) != os.Geteuid() || os.FileMode(st.Mode&0777) != 0700 {
		return "", false
	}
	return filepath.Join(a.Root, "guard", "shell", a.Pane, "claude-prefix"), true
}

// trustedClaudePrefixCall recognizes the outer shell hook (exec-string /
// zsh-debug / bash-debug) running this pane's own verified claude-prefix
// wrapper for a Claude pane with a single literal canonical Claude bootstrap
// argument. Passing it through defers line inspection to `ikesu guard
// claude-prefix`, which unwraps the bootstrap (never entering claude-harness
// because canonical bootstraps are mutually exclusive with harness lines) so
// inline AI_GUARD_REQUEST_REASON and destination tiers apply to the inner
// command.
func trustedClaudePrefixCall(i Input, line string) bool {
	if !has([]string{"exec-string", "zsh-debug", "bash-debug"}, i.LineVia) {
		return false
	}
	// Fast path before any parsing or filesystem/lock checks.
	if !strings.Contains(line, "/claude-prefix") {
		return false
	}
	line = strings.TrimPrefix(line, claudeReturnTo)
	tree, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(line), "claude prefix call")
	if err != nil || len(tree.Stmts) != 1 {
		return false
	}
	stmt := tree.Stmts[0]
	if stmt.Negated || stmt.Background || stmt.Coprocess || len(stmt.Redirs) != 0 {
		return false
	}
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Assigns) != 0 || len(call.Args) != 2 {
		return false
	}
	cmd, ok := claudeLiteral(call.Args[0])
	if !ok || filepath.Base(cmd) != "claude-prefix" {
		return false
	}
	arg, ok := claudeLiteral(call.Args[1])
	if !ok || ClaudePrefixLine(i, arg) == arg {
		return false
	}
	prefixPath, ok := paneClaudePrefix(i)
	return ok && cmd == prefixPath
}

func claudeWord(value string) *syntax.Word {
	return &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: value}}}
}
func claudeLiteral(word *syntax.Word) (string, bool) {
	if !claudeLiteralParts(word.Parts, false) {
		return "", false
	}
	return singleExpandedField(&expand.Config{Env: expand.ListEnviron(), NoUnset: true}, word)
}

func claudeLiteralParts(parts []syntax.WordPart, quoted bool) bool {
	for _, part := range parts {
		switch p := part.(type) {
		case *syntax.Lit:
			if !quoted && strings.ContainsAny(p.Value, "*?[{~") {
				return false
			}
		case *syntax.SglQuoted:
			if p.Dollar {
				return false
			}
		case *syntax.DblQuoted:
			if !claudeLiteralParts(p.Parts, true) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// PrepareClaude is used only for a directly launched Claude process. Shell
// launches use the matching function so ordinary panes and Codex keep their env.
func (a *Assets) PrepareClaude(env []string) []string {
	if !a.injected {
		return env
	}
	m := EnvMap(env)
	old, exists := m["CLAUDE_CODE_SHELL_PREFIX"]
	prefix := filepath.Join(a.Root, "guard", "shell", a.Pane, "claude-prefix")
	m["IKESU_GUARD_CLAUDE_PREFIX_ORIG"] = old
	m["IKESU_GUARD_CLAUDE_PREFIX_SET"] = ""
	if exists {
		m["IKESU_GUARD_CLAUDE_PREFIX_SET"] = "x"
	}
	m["CLAUDE_CODE_SHELL_PREFIX"] = prefix
	m["IKESU_GUARD_CLAUDE_PREFIX"] = prefix
	return environment(m)
}
