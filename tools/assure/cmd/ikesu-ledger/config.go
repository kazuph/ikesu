package main

import (
	"bufio"
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
)

// configWeakening reports CI and lint configuration changes that switch a
// check off: a CI job that disappears, a linter taken out of `enable`, a
// changed `default`, and new entries under `disable` or any exclusion list.
// Edits inside a job are recorded through the TCB path list, not judged.
func configWeakening(repo, base string, root *os.Root) ([]string, error) {
	var weak []string
	listed, err := git(repo, "ls-tree", "--name-only", base, "--", ".github/workflows/")
	if err != nil {
		return nil, err
	}
	for _, name := range strings.Fields(string(listed)) {
		if ext := path.Ext(name); ext != ".yml" && ext != ".yaml" {
			continue
		}
		before, err := git(repo, "show", base+":"+name)
		if err != nil {
			return nil, err
		}
		after, err := root.ReadFile(name)
		if errors.Is(err, fs.ErrNotExist) {
			weak = append(weak, "CI ワークフローの削除: "+name)
			continue
		}
		if err != nil {
			return nil, err
		}
		jobs := workflowJobs(after)
		for _, job := range workflowJobs(before) {
			if !slices.Contains(jobs, job) {
				weak = append(weak, "CI ジョブの削除: "+name+" "+job)
			}
		}
	}
	tracked, err := git(repo, "ls-tree", "--name-only", base, "--", ".golangci.yml")
	if err != nil {
		return nil, err
	}
	if len(tracked) == 0 {
		return weak, nil // the base has no lint configuration to weaken
	}
	before, err := git(repo, "show", base+":.golangci.yml")
	if err != nil {
		return nil, err
	}
	after, err := root.ReadFile(".golangci.yml")
	if errors.Is(err, fs.ErrNotExist) {
		return append(weak, "lint 設定の削除: .golangci.yml"), nil
	}
	if err != nil {
		return nil, err
	}
	return append(weak, lintWeakening(yamlItems(before), yamlItems(after))...), nil
}

var jobLine = regexp.MustCompile(`^  ([A-Za-z0-9_-]+):\s*(#.*)?$`)

// workflowJobs lists the job ids under the top-level `jobs:` key.
func workflowJobs(data []byte) []string {
	var jobs []string
	inJobs := false
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := scanner.Text()
		if line != "" && line[0] != ' ' && line[0] != '#' {
			inJobs = strings.HasPrefix(line, "jobs:")
			continue
		}
		if m := jobLine.FindStringSubmatch(line); inJobs && m != nil {
			jobs = append(jobs, m[1])
		}
	}
	return jobs
}

// yamlItems flattens a block-style YAML file into "a.b.c: value" lines for
// scalars and "a.b.c[]: value" lines for list items. Comments are ignored.
type yamlLevel struct {
	indent int
	key    string
}

func yamlItems(data []byte) []string {
	var stack []yamlLevel
	var items []string
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		raw := scanner.Text()
		if i := strings.Index(raw, " #"); i >= 0 {
			raw = raw[:i]
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(raw) - len(strings.TrimLeft(raw, " "))
		if strings.HasPrefix(trimmed, "- ") {
			for len(stack) > 0 && stack[len(stack)-1].indent >= indent {
				stack = stack[:len(stack)-1]
			}
			items = append(items, keyPath(stack)+"[]: "+strings.TrimSpace(trimmed[2:]))
			continue
		}
		for len(stack) > 0 && stack[len(stack)-1].indent >= indent {
			stack = stack[:len(stack)-1]
		}
		key, value, _ := strings.Cut(trimmed, ":")
		stack = append(stack, yamlLevel{indent, key})
		if value = strings.TrimSpace(value); value != "" {
			items = append(items, keyPath(stack)+": "+value)
		}
	}
	return items
}

func keyPath(stack []yamlLevel) string {
	keys := make([]string, len(stack))
	for i, l := range stack {
		keys[i] = l.key
	}
	return strings.Join(keys, ".")
}

// lintWeakening compares flattened .golangci.yml items.
func lintWeakening(before, after []string) []string {
	var weak []string
	for _, item := range before {
		key, _, _ := strings.Cut(item, ": ")
		switch {
		case strings.HasSuffix(key, ".enable[]") && !slices.Contains(after, item):
			weak = append(weak, "lint の有効化の削除: "+item)
		case key == "linters.default" && !slices.Contains(after, item):
			weak = append(weak, "lint の default の変更: "+item)
		}
	}
	for _, item := range after {
		key, _, _ := strings.Cut(item, ": ")
		if slices.Contains(before, item) {
			continue
		}
		if strings.HasSuffix(key, ".disable[]") || strings.Contains(key, "exclu") {
			weak = append(weak, "lint の除外の追加: "+item)
		}
	}
	return weak
}
