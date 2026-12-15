package main

import (
	"strings"
	"testing"
)

const lintBase = `version: "2"
run:
  timeout: 10m
  tests: true
linters:
  default: standard
  enable:
    - errorlint
    - exhaustive
  settings:
    errcheck:
      exclude-functions:
        - fmt.Fprint
    staticcheck:
      checks:
        - all
        - -ST1000
    exhaustive:
      default-signifies-exhaustive: false
  exclusions:
    generated: lax
    rules:
      - path: _test\.go
        linters:
          - errcheck
      - path: _darwin\.go
        linters:
          - staticcheck
        text: "SA1019: x"
`

// The lint configuration is compared as YAML structure, so the flow style,
// a broadened or newly combined exclusion rule and switched-off settings are
// all caught; adding checks or removing exclusions stays allowed.
func TestLintConfigStructuralWeakening(t *testing.T) {
	t.Parallel()
	r := func(old, next string) func(string) string {
		return func(s string) string { return strings.Replace(s, old, next, 1) }
	}
	for _, tc := range []struct {
		name string
		edit func(string) string
		want string // empty: allowed
	}{
		{"same", r("", ""), ""},
		{"linter added", r("    - exhaustive\n", "    - exhaustive\n    - nilnil\n"), ""},
		{"new linter with its settings", r("    - exhaustive\n  settings:\n", "    - exhaustive\n    - nilnil\n  settings:\n    nilnil:\n      checked-types:\n        - ptr\n"), ""},
		{"errcheck exclusion removed", r("        - fmt.Fprint\n", ""), ""},
		{"staticcheck opt-out removed", r("        - -ST1000\n", ""), ""},
		{"exclusion rule removed", r("      - path: _test\\.go\n        linters:\n          - errcheck\n", ""), ""},
		{"exclusion rule narrowed", r("      - path: _test\\.go\n        linters:\n          - errcheck\n", "      - path: _test\\.go\n        linters:\n          - errcheck\n        text: Close\n"), ""},
		{"generated exclusion stricter", r("generated: lax", "generated: strict"), ""},
		{"linter removed", r("    - exhaustive\n", ""), "lint の有効化の削除"},
		{"default changed", r("default: standard", "default: none"), "default"},
		{"errcheck exclusion added", r("        - fmt.Fprint\n", "        - fmt.Fprint\n        - os.Chmod\n"), "exclude-functions"},
		{"block disable", r("  settings:\n", "  disable:\n    - errcheck\n  settings:\n"), "disable"},
		{"flow disable", r("  settings:\n", "  disable: [errcheck]\n  settings:\n"), "disable"},
		{"rule text deleted", r("        text: \"SA1019: x\"\n", ""), "除外ルール"},
		{"rule from existing items", r("    rules:\n", "    rules:\n      - path: _test\\.go\n        linters:\n          - staticcheck\n"), "除外ルール"},
		{"rule without linters", r("    rules:\n", "    rules:\n      - path: _test\\.go\n"), "除外ルール"},
		{"tests off", r("tests: true", "tests: false"), "run.tests"},
		{"tests key removed", r("  tests: true\n", ""), ""},
		{"negated staticcheck check", r("        - -ST1000\n", "        - -ST1000\n        - -SA*\n"), "-SA*"},
		{"setting loosened", r("default-signifies-exhaustive: false", "default-signifies-exhaustive: true"), "設定"},
		{"setting block removed", r("    exhaustive:\n      default-signifies-exhaustive: false\n", ""), "設定"},
		{"exclusion path added", r("    generated: lax\n", "    generated: lax\n    paths:\n      - internal\n"), "paths"},
		{"issues only new", r("linters:\n", "issues:\n  new: true\nlinters:\n"), "issues"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := newRepo(t, map[string]string{".golangci.yml": lintBase})
			repo.write(".golangci.yml", tc.edit(lintBase))
			got := strings.Join(repo.configWeak(), "\n")
			if tc.want == "" && got != "" || tc.want != "" && !strings.Contains(got, tc.want) {
				t.Fatalf("weakening %q, want %q", got, tc.want)
			}
		})
	}
}
