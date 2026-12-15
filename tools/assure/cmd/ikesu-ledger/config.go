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

// baseFile reads a file of the base commit, reporting fs.ErrNotExist when
// the base has no such file.
func baseFile(repo, base, name string) ([]byte, error) {
	listed, err := git(repo, "ls-tree", "--name-only", base, "--", name)
	if err != nil {
		return nil, err
	}
	if len(listed) == 0 {
		return nil, &fs.PathError{Op: "read", Path: base + ":" + name, Err: fs.ErrNotExist}
	}
	return git(repo, "show", base+":"+name)
}

// configWeakening reports CI, gate and lint configuration changes that
// switch a check off: a CI job that disappears from any workflow, a gate
// file (gateWorkflows, gateScripts) that loses or changes what the base
// checks, and a lint configuration that checks less (lintWeakening).
// Additions to gate files are recorded through the TCB path list.
func configWeakening(repo, base string, root *os.Root) ([]string, error) {
	var weak []string
	listed, err := git(repo, "ls-tree", "--name-only", base, "--", ".github/workflows/")
	if err != nil {
		return nil, err
	}
	for _, name := range strings.Fields(string(listed)) {
		if ext := path.Ext(name); ext != ".yml" && ext != ".yaml" || slices.Contains(gateWorkflows, name) {
			continue // gate workflows are compared structurally below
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
	for _, name := range append(slices.Clone(gateWorkflows), gateScripts...) {
		before, err := baseFile(repo, base, name)
		if errors.Is(err, fs.ErrNotExist) {
			continue // nothing in the base to weaken
		}
		if err != nil {
			return nil, err
		}
		after, err := root.ReadFile(name)
		if errors.Is(err, fs.ErrNotExist) {
			weak = append(weak, "検査の入口の削除: "+name)
			continue
		}
		if err != nil {
			return nil, err
		}
		if slices.Contains(gateWorkflows, name) {
			weak = append(weak, workflowWeakening(name, before, after)...)
		} else {
			weak = append(weak, scriptWeakening(name, before, after)...)
		}
	}
	before, err := baseFile(repo, base, ".golangci.yml")
	if errors.Is(err, fs.ErrNotExist) {
		return weak, nil // the base has no lint configuration to weaken
	}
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
