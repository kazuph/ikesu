package main

import (
	"strings"
	"testing"
)

const ciBase = `name: CI
on:
  pull_request:
  push:
    branches: [main]
permissions:
  contents: read
jobs:
  test:
    runs-on: ubuntu-24.04
    timeout-minutes: 20
    steps:
      - uses: actions/checkout@v4
      - name: Test
        run: |
          go test ./...
          go vet ./...
      - run: echo done
  lint:
    runs-on: ubuntu-24.04
    steps:
      - name: Lint
        run: golangci-lint run
`

const scriptBase = "#!/bin/bash\nset -euo pipefail\nfirst check\nsecond check\n"

func gateFixture(t *testing.T) *repoFixture {
	return newRepo(t, map[string]string{
		".github/workflows/ci.yml":           ciBase,
		".github/workflows/assure-delta.yml": strings.Replace(ciBase, "name: CI", "name: Assure delta", 1),
		".github/workflows/other.yml":        "on: push\njobs:\n  only:\n    runs-on: x\n    steps:\n      - run: a\n",
		"scripts/assure.sh":                  scriptBase,
		"scripts/tlc.sh":                     scriptBase,
		"docs/formal/lean/Audit.lean":        "import Lean\n\nrun_cmd do\n  check\n",
	})
}

// Gate files are compared structurally: every existing step, command and
// script line must survive unchanged; new jobs, steps and lines are allowed.
func TestGateFilesStructuralWeakening(t *testing.T) {
	t.Parallel()
	const ci = ".github/workflows/ci.yml"
	for _, tc := range []struct {
		name, file, old, next, want string
	}{
		{"unchanged", ci, "", "", ""},
		{"new job", ci, "  lint:\n", "  extra:\n    runs-on: x\n    steps:\n      - run: more\n  lint:\n", ""},
		{"new step", ci, "      - run: echo done\n", "      - run: echo done\n      - name: More\n        run: more\n", ""},
		{"new trigger", ci, "  pull_request:\n", "  pull_request:\n  merge_group:\n", ""},
		{"shorter timeout", ci, "timeout-minutes: 20", "timeout-minutes: 10", ""},
		{"script line appended", "scripts/assure.sh", "second check\n", "second check\nthird check\n", ""},
		{"audit line inserted", "docs/formal/lean/Audit.lean", "  check\n", "  check\n  more\n", ""},
		{"job removed", ci, "  lint:\n    runs-on: ubuntu-24.04\n    steps:\n      - name: Lint\n        run: golangci-lint run\n", "", "lint"},
		{"named step removed", ci, "      - name: Test\n        run: |\n          go test ./...\n          go vet ./...\n", "", "Test"},
		{"run text changed", ci, "          go vet ./...\n", "", "run"},
		{"unnamed run step changed", ci, "      - run: echo done\n", "      - run: echo skipped\n", "echo done"},
		{"uses changed", ci, "actions/checkout@v4", "actions/checkout@v3", "actions/checkout"},
		{"with added", ci, "      - uses: actions/checkout@v4\n", "      - uses: actions/checkout@v4\n        with:\n          ref: main\n", "with"},
		{"step if added", ci, "      - name: Test\n", "      - name: Test\n        if: false\n", "if"},
		{"job if added", ci, "    timeout-minutes: 20\n", "    timeout-minutes: 20\n    if: false\n", "if"},
		{"job continue-on-error", ci, "    timeout-minutes: 20\n", "    timeout-minutes: 20\n    continue-on-error: true\n", "continue-on-error"},
		{"step continue-on-error", ci, "      - name: Lint\n", "      - name: Lint\n        continue-on-error: true\n", "continue-on-error"},
		{"trigger removed", ci, "  push:\n    branches: [main]\n", "", "push"},
		{"trigger narrowed", ci, "  pull_request:\n", "  pull_request:\n    paths: [docs/**]\n", "pull_request"},
		{"permissions broadened", ci, "contents: read", "contents: write", "permissions"},
		{"permissions removed", ci, "permissions:\n  contents: read\n", "", "permissions"},
		{"job permissions broadened", ci, "    timeout-minutes: 20\n", "    timeout-minutes: 20\n    permissions: write-all\n", "permissions"},
		{"runs-on changed", ci, "  test:\n    runs-on: ubuntu-24.04\n", "  test:\n    runs-on: macos-15\n", "runs-on"},
		{"delta workflow step removed", ".github/workflows/assure-delta.yml", "      - run: echo done\n", "", "echo done"},
		{"script line removed", "scripts/assure.sh", "first check\n", "", "first check"},
		{"script line edited", "scripts/tlc.sh", "second check\n", "second  check\n", "second check"},
		{"script lines reordered", "scripts/assure.sh", "first check\nsecond check\n", "second check\nfirst check\n", "check"},
		{"audit line removed", "docs/formal/lean/Audit.lean", "  check\n", "", "check"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := gateFixture(t)
			if tc.old != "" || tc.next != "" {
				repo.replace(tc.file, tc.old, tc.next)
			}
			got := strings.Join(repo.configWeak(), "\n")
			if tc.want == "" && got != "" || tc.want != "" && (!strings.Contains(got, tc.want) || !strings.Contains(got, tc.file)) {
				t.Fatalf("weakening %q, want %q in %s", got, tc.want, tc.file)
			}
		})
	}
	for _, gate := range []string{".github/workflows/assure-delta.yml", "scripts/assure.sh", "scripts/tlc.sh", "docs/formal/lean/Audit.lean"} {
		t.Run("deleted "+gate, func(t *testing.T) {
			t.Parallel()
			repo := gateFixture(t)
			repo.remove(gate)
			if got := strings.Join(repo.configWeak(), "\n"); !strings.Contains(got, gate) {
				t.Fatalf("deleting %s: %q", gate, got)
			}
		})
	}
}
