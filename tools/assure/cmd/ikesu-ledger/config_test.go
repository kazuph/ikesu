package main

import (
	"slices"
	"strings"
	"testing"
)

func TestWorkflowJobsReadsOnlyTopLevelJobs(t *testing.T) {
	const yml = "name: CI\non:\n  push:\njobs:\n  lint:\n    runs-on: x\n    steps:\n      - run: a\n  guard: # comment\n    runs-on: y\nenv:\n  other: 1\n"
	if got := workflowJobs([]byte(yml)); !slices.Equal(got, []string{"lint", "guard"}) {
		t.Fatalf("jobs = %v", got)
	}
}

func TestLintWeakening(t *testing.T) {
	const base = `version: "2"
linters:
  default: standard
  enable:
    - errorlint
    - exhaustive
  settings:
    errcheck:
      exclude-functions:
        - fmt.Fprint
`
	for _, tc := range []struct {
		name, head, want string
	}{
		{"same", base, ""},
		{"linter added", strings.Replace(base, "    - exhaustive\n", "    - exhaustive\n    - nilnil\n", 1), ""},
		{"exclusion removed", strings.Replace(base, "        - fmt.Fprint\n", "", 1), ""},
		{"linter removed", strings.Replace(base, "    - exhaustive\n", "", 1), "lint の有効化の削除: linters.enable[]: exhaustive"},
		{"default changed", strings.Replace(base, "default: standard", "default: none", 1), "lint の default の変更: linters.default: standard"},
		{"exclusion added", strings.Replace(base, "        - fmt.Fprint\n", "        - fmt.Fprint\n        - os.Chmod\n", 1),
			"lint の除外の追加: linters.settings.errcheck.exclude-functions[]: os.Chmod"},
		{"disabled", base + "  disable:\n    - errcheck\n", "lint の除外の追加: linters.disable[]: errcheck"},
	} {
		got := strings.Join(lintWeakening(yamlItems([]byte(base)), yamlItems([]byte(tc.head))), "\n")
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
