package guard

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// direnvEnvKnown reports whether the environment direnv adds for dir is known
// to leave the inner command as it would run directly: the nearest .envrc
// only sets variables, and none of them changes which program a name finds,
// how a shell or an interpreter starts, which repository git uses, or the
// guard's own state. Without a .envrc nothing is added. Anything else (other
// statements, a .env that direnv could load, an unreadable file) is unknown.
func direnvEnvKnown(dir string) bool {
	loadDotenv := direnvLoadsDotenv()
	for d := filepath.Clean(dir); ; {
		envrc := filepath.Join(d, ".envrc")
		if info, err := os.Stat(envrc); err == nil {
			return info.Mode().IsRegular() && info.Size() <= 1<<20 && envrcOnlySetsPlainVariables(envrc)
		} else if !os.IsNotExist(err) {
			return false
		}
		if loadDotenv {
			if _, err := os.Stat(filepath.Join(d, ".env")); !os.IsNotExist(err) {
				return false
			}
		}
		parent := filepath.Dir(d)
		if parent == d {
			return true
		}
		d = parent
	}
}

func direnvLoadsDotenv() bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return true
	}
	config := os.Getenv("XDG_CONFIG_HOME")
	if config == "" {
		config = filepath.Join(home, ".config")
	}
	for _, name := range []string{"direnv.toml", "config.toml"} {
		b, err := os.ReadFile(filepath.Join(config, "direnv", name))
		if err == nil && regexp.MustCompile(`(?m)^\s*load_dotenv\s*=\s*true`).Match(b) {
			return true
		}
	}
	return false
}

func envrcOnlySetsPlainVariables(path string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	tree, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(string(b)), ".envrc")
	if err != nil {
		return false
	}
	for _, stmt := range tree.Stmts {
		if stmt.Background || stmt.Coprocess || stmt.Negated || len(stmt.Redirs) != 0 {
			return false
		}
		var assigns []*syntax.Assign
		switch c := stmt.Cmd.(type) {
		case *syntax.DeclClause:
			if c.Variant == nil || c.Variant.Value != "export" {
				return false
			}
			assigns = c.Args
		case *syntax.CallExpr:
			if len(c.Args) != 0 {
				return false
			}
			assigns = c.Assigns
		default:
			return false
		}
		for _, a := range assigns {
			if a.Name == nil || a.Naked || a.Array != nil || a.Index != nil || direnvChangesStartup(a.Name.Value) {
				return false
			}
		}
	}
	return true
}

func direnvChangesStartup(name string) bool {
	if startupVariable(name) {
		return true
	}
	for _, prefix := range []string{"LD_", "DYLD_", "GIT_", "IKESU_", "AI_GUARD_", "BASH_FUNC_"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return has([]string{"PATH", "HOME", "SHELL", "IFS", "SHELLOPTS", "BASHOPTS", "PS4", "PROMPT_COMMAND", "NODE_OPTIONS", "NODE_PATH", "PYTHONSTARTUP", "PYTHONPATH", "PYTHONHOME", "PYTHONUSERBASE", "PERL5OPT", "PERL5LIB", "PERLLIB", "RUBYOPT", "RUBYLIB", "BUN_OPTIONS", "DENO_DIR", "GEM_HOME", "GEM_PATH", "NPM_CONFIG_PREFIX", "npm_config_prefix", "XDG_CONFIG_HOME"}, name)
}
