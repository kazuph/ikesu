package main

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// gateWorkflows and gateScripts are the files that run or judge the
// verification. Changes to them are judged structurally: what the base
// checks must survive verbatim, and only additions pass.
var gateWorkflows = []string{".github/workflows/ci.yml", ".github/workflows/assure-delta.yml"}
var gateScripts = []string{"scripts/assure.sh", "scripts/tlc.sh", "docs/formal/lean/Audit.lean"}

// scriptWeakening requires every non-empty base line to appear in the head
// in the same relative order. A whitespace-only edit changes the line.
func scriptWeakening(name string, before, after []byte) []string {
	head := strings.Split(string(after), "\n")
	var weak []string
	next := 0
	for i, line := range strings.Split(string(before), "\n") {
		if line == "" {
			continue
		}
		found := slices.Index(head[next:], line)
		if found < 0 {
			weak = append(weak, fmt.Sprintf("検査の入口の行の削除・変更・順序の変更: %s:%d: %s", name, i+1, line))
			continue
		}
		next += found + 1
	}
	return weak
}

// permission levels: none < read < write.
var permissionLevels = []string{"none", "read", "write"}

// permissionScopes are GitHub's token scopes; levels are compared for each.
var permissionScopes = []string{"actions", "attestations", "checks", "contents", "deployments", "discussions",
	"id-token", "issues", "models", "packages", "pages", "pull-requests", "repository-projects",
	"security-events", "statuses"}

// permissionLevel returns the level each scope gets. An absent block
// inherits the repository default, which may be write.
func permissionLevel(v any, present bool) map[string]int {
	levels := make(map[string]int)
	var all int
	switch value := v.(type) {
	case string:
		switch value {
		case "read-all":
			all = 1
		case "write-all":
			all = 2
		default:
			all = 2 // unknown: assume the broadest
		}
	case map[string]any:
		for scope, level := range value {
			l := slices.Index(permissionLevels, fmt.Sprint(level))
			if l < 0 {
				l = 2
			}
			levels[scope] = l
		}
		all = 0
	default:
		all = 2
		if present && v == nil {
			all = 0 // `permissions:` with no value grants nothing
		}
	}
	if !present {
		all = 2
	}
	for _, scope := range permissionScopes {
		if _, ok := levels[scope]; !ok {
			levels[scope] = all
		}
	}
	return levels
}

func broadened(before, after map[string]int) []string {
	var out []string
	for _, scope := range slices.Sorted(maps.Keys(after)) {
		if after[scope] > before[scope] {
			out = append(out, fmt.Sprintf("%s %s → %s", scope, permissionLevels[before[scope]], permissionLevels[after[scope]]))
		}
	}
	return out
}

// triggers normalizes `on:` (a name, a list of names or a mapping).
func triggers(v any) map[string]any {
	out := make(map[string]any)
	switch value := v.(type) {
	case string:
		out[value] = nil
	case []any:
		for _, name := range value {
			out[fmt.Sprint(name)] = nil
		}
	case map[string]any:
		maps.Copy(out, value)
	}
	return out
}

type step struct {
	id     string
	fields map[string]any
}

// workflowSteps identifies each step by its name, else by its action and
// position among unnamed steps of that action, else by its command text.
func workflowSteps(v any) []step {
	list, _ := v.([]any)
	seen := make(map[string]int)
	var out []step
	for _, item := range list {
		fields, _ := item.(map[string]any)
		var id string
		switch {
		case fields["name"] != nil:
			id = "name: " + fmt.Sprint(fields["name"])
		case fields["uses"] != nil:
			id = "uses: " + fmt.Sprint(fields["uses"])
		default:
			id = "run: " + fmt.Sprint(fields["run"])
		}
		seen[id]++
		if seen[id] > 1 {
			id += fmt.Sprintf(" (#%d)", seen[id])
		}
		out = append(out, step{id, fields})
	}
	return out
}

// stepFields must stay identical on an existing step; `if` and
// `continue-on-error` are judged separately.
var stepFields = []string{"run", "uses", "with", "shell", "env", "working-directory", "id"}

// jobFields must stay identical on an existing job.
var jobFields = []string{"runs-on", "strategy", "container", "services", "uses", "with", "secrets", "env", "defaults"}

// looser reports whether head adds or changes a condition (`if`) or makes a
// failure pass (`continue-on-error`) compared with base.
func looser(base, head map[string]any, key string) bool {
	v, ok := head[key]
	if !ok || reflect.DeepEqual(base[key], v) {
		return false
	}
	return !(key == "continue-on-error" && v == false)
}

// workflowWeakening compares a gate workflow structurally. Weakening: a base
// trigger removed or changed, permissions broadened (workflow or job), a
// changed workflow env or defaults, a base job removed or its runner,
// matrix, env or reusable call changed, a base step removed, reordered or
// changed (run, uses, with, shell, env, working-directory, id), and an `if`
// or `continue-on-error` added or changed on an existing job or step. New
// jobs, steps and triggers pass, and so does a shorter timeout.
func workflowWeakening(name string, before, after []byte) []string {
	base, err := yamlMap(before)
	if err != nil {
		return []string{"base の CI ワークフローを読めない: " + name + ": " + err.Error()}
	}
	head, err := yamlMap(after)
	if err != nil {
		return []string{"CI ワークフローを読めない: " + name + ": " + err.Error()}
	}
	var weak []string
	weaken := func(format string, args ...any) {
		weak = append(weak, fmt.Sprintf("CI ゲートの弱化: %s: ", name)+fmt.Sprintf(format, args...))
	}
	baseOn, headOn := triggers(base["on"]), triggers(head["on"])
	for _, trigger := range slices.Sorted(maps.Keys(baseOn)) {
		config, ok := headOn[trigger]
		switch {
		case !ok:
			weaken("トリガーの削除: on.%s", trigger)
		case !reflect.DeepEqual(baseOn[trigger], config):
			weaken("トリガーの変更: on.%s", trigger)
		}
	}
	basePerm, baseHas := base["permissions"]
	headPerm, headHas := head["permissions"]
	workflowBefore, workflowAfter := permissionLevel(basePerm, baseHas), permissionLevel(headPerm, headHas)
	for _, change := range broadened(workflowBefore, workflowAfter) {
		weaken("permissions の拡大: %s", change)
	}
	for _, key := range []string{"env", "defaults"} {
		if !reflect.DeepEqual(base[key], head[key]) {
			weaken("ワークフローの %s の変更", key)
		}
	}
	baseJobs, headJobs := child(base, "jobs"), child(head, "jobs")
	for _, id := range slices.Sorted(maps.Keys(baseJobs)) {
		job, _ := baseJobs[id].(map[string]any)
		next, ok := headJobs[id].(map[string]any)
		if !ok {
			weaken("ジョブの削除: %s", id)
			continue
		}
		effective := func(job map[string]any, workflow map[string]int) map[string]int {
			if v, ok := job["permissions"]; ok {
				return permissionLevel(v, true)
			}
			return workflow
		}
		for _, change := range broadened(effective(job, workflowBefore), effective(next, workflowAfter)) {
			weaken("ジョブ %s の permissions の拡大: %s", id, change)
		}
		for _, key := range []string{"if", "continue-on-error"} {
			if looser(job, next, key) {
				weaken("ジョブ %s の %s の追加・変更: %s", id, key, flow(next[key]))
			}
		}
		for _, key := range jobFields {
			if !reflect.DeepEqual(job[key], next[key]) {
				weaken("ジョブ %s の %s の変更", id, key)
			}
		}
		headSteps := workflowSteps(next["steps"])
		position := make(map[string]int)
		for i, s := range headSteps {
			position[s.id] = i
		}
		last := -1
		for _, old := range workflowSteps(job["steps"]) {
			i, ok := position[old.id]
			if !ok {
				weaken("ジョブ %s のステップの削除: %s", id, old.id)
				continue
			}
			if i < last {
				weaken("ジョブ %s のステップの順序の変更: %s", id, old.id)
			}
			last = max(last, i)
			current := headSteps[i].fields
			for _, key := range stepFields {
				if !reflect.DeepEqual(old.fields[key], current[key]) {
					weaken("ジョブ %s のステップ %s の %s の変更", id, old.id, key)
				}
			}
			for _, key := range []string{"if", "continue-on-error"} {
				if looser(old.fields, current, key) {
					weaken("ジョブ %s のステップ %s の %s の追加・変更: %s", id, old.id, key, flow(current[key]))
				}
			}
		}
	}
	return weak
}
