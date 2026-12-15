package main

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// yamlMap decodes a YAML document whose top level is a mapping. Aliases and
// merge keys are resolved, so every way of writing the same structure
// compares equal.
func yamlMap(data []byte) (map[string]any, error) {
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if doc == nil {
		doc = map[string]any{}
	}
	return doc, nil
}

// child returns the mapping under key, or nil.
func child(m map[string]any, key string) map[string]any {
	next, _ := m[key].(map[string]any)
	return next
}

// scalars returns a list (or a single scalar) as strings.
func scalars(v any) []string {
	switch list := v.(type) {
	case nil:
		return nil
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			out = append(out, flow(item))
		}
		return out
	default:
		return []string{flow(v)}
	}
}

// flow renders a YAML value on one line for messages and comparisons.
func flow(v any) string {
	switch v.(type) {
	case map[string]any, []any:
		var node yaml.Node
		if err := node.Encode(v); err != nil {
			return fmt.Sprint(v)
		}
		setFlow(&node)
		data, err := yaml.Marshal(&node)
		if err != nil {
			return fmt.Sprint(v)
		}
		return strings.TrimSpace(string(data))
	}
	return fmt.Sprint(v)
}

func setFlow(node *yaml.Node) {
	node.Style |= yaml.FlowStyle
	for _, c := range node.Content {
		setFlow(c)
	}
}

func added(before, after []string) []string {
	var out []string
	for _, item := range after {
		if !slices.Contains(before, item) {
			out = append(out, item)
		}
	}
	return out
}

// standardLinters is golangci-lint v2's `default: standard` set.
var standardLinters = []string{"errcheck", "govet", "ineffassign", "staticcheck", "unused"}

// generatedModes orders exclusions.generated from excluding nothing to
// excluding the most; an absent value is golangci-lint's default, lax.
var generatedModes = []string{"disable", "strict", "lax"}

// exclusionRuleFields are the conjunctive constraints of an exclusion rule.
// A rule excludes an issue only when every constraint it has matches.
var exclusionRuleFields = []string{"path", "path-except", "text", "source"}

// narrowerRule reports whether every issue the head rule excludes is also
// excluded by the base rule: the head rule keeps each constraint of the base
// rule verbatim (regular expressions are compared as text, since inclusion
// between them is not decided here) and may add more.
func narrowerRule(head, base map[string]any) bool {
	if reflect.DeepEqual(head, base) {
		return true
	}
	for key := range head {
		if key != "linters" && !slices.Contains(exclusionRuleFields, key) {
			return false // an unknown field: cannot judge
		}
	}
	for _, key := range exclusionRuleFields {
		if want, ok := base[key]; ok && !reflect.DeepEqual(head[key], want) {
			return false
		}
	}
	if want, ok := base["linters"]; ok {
		have := scalars(head["linters"])
		if len(have) == 0 {
			return false
		}
		for _, linter := range have {
			if !slices.Contains(scalars(want), linter) {
				return false
			}
		}
	}
	return true
}

// settingLeaves flattens linters.settings into "linter.key: value" leaves
// and "linter.key[]: item" list items.
func settingLeaves(prefix string, v any, out *[]string) {
	switch value := v.(type) {
	case nil:
		// An empty value is the same as an absent one.
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(value)) {
			name := key
			if prefix != "" {
				name = prefix + "." + key
			}
			settingLeaves(name, value[key], out)
		}
	case []any:
		for _, item := range value {
			*out = append(*out, prefix+"[]: "+flow(item))
		}
	default:
		*out = append(*out, prefix+": "+flow(value))
	}
}

// relaxingSetting reports whether the entries of a setting relax a linter,
// so that removing an entry only tightens it.
func relaxingSetting(path string) bool {
	last := path[strings.LastIndex(path, ".")+1:]
	for _, word := range []string{"exclude", "ignore", "disable", "allow"} {
		if strings.Contains(last, word) {
			return true
		}
	}
	return false
}

// yamlItems returns the configuration text that lintWeakening parses and
// compares as YAML structure (the configuration was once compared as
// flattened lines; the name and signature are kept for the base tests).
func yamlItems(data []byte) []string { return []string{string(data)} }

// lintWeakening compares two golangci-lint v2 configurations as YAML
// structure. Weakening: a removed enable, a changed default, an added
// disable (any style), an exclusion (path, preset, generated mode or rule)
// that is new or broader than every base rule, run.tests switched off, a
// changed run or issues setting, an added negated or relaxing linter
// setting and a removed or changed setting that tightened a linter. Adding
// linters or checks and removing exclusions stay allowed.
func lintWeakening(before, after []string) []string {
	base, err := yamlMap([]byte(strings.Join(before, "\n")))
	if err != nil {
		return []string{"base の lint 設定を読めない: " + err.Error()}
	}
	head, err := yamlMap([]byte(strings.Join(after, "\n")))
	if err != nil {
		return []string{"lint 設定を読めない: " + err.Error()}
	}
	var weak []string
	weaken := func(format string, args ...any) { weak = append(weak, fmt.Sprintf(format, args...)) }

	for _, key := range slices.Sorted(maps.Keys(mergeKeys(base, head))) {
		switch key {
		case "version", "linters", "run", "issues", "formatters", "output", "severity":
		default:
			if !reflect.DeepEqual(base[key], head[key]) {
				weaken("lint 設定の未知の項目の変更: %s", key)
			}
		}
	}

	baseRun, headRun := child(base, "run"), child(head, "run")
	for _, key := range slices.Sorted(maps.Keys(mergeKeys(baseRun, headRun))) {
		switch key {
		case "timeout", "concurrency", "allow-parallel-runners", "allow-serial-runners":
		case "tests":
			// Absent means true in golangci-lint v2.
			if v, ok := headRun[key]; ok && v != true && baseRun[key] != v {
				weaken("lint の run.tests の無効化: %v", v)
			}
		default:
			if !reflect.DeepEqual(baseRun[key], headRun[key]) {
				weaken("lint の run.%s の変更: %s → %s", key, flow(baseRun[key]), flow(headRun[key]))
			}
		}
	}

	baseIssues, headIssues := child(base, "issues"), child(head, "issues")
	for _, key := range slices.Sorted(maps.Keys(headIssues)) {
		if !reflect.DeepEqual(baseIssues[key], headIssues[key]) {
			weaken("lint の issues.%s の追加・変更: %s", key, flow(headIssues[key]))
		}
	}

	baseLinters, headLinters := child(base, "linters"), child(head, "linters")
	for _, key := range slices.Sorted(maps.Keys(mergeKeys(baseLinters, headLinters))) {
		switch key {
		case "default", "enable", "disable", "settings", "exclusions":
		default:
			if !reflect.DeepEqual(baseLinters[key], headLinters[key]) {
				weaken("lint の linters.%s の変更", key)
			}
		}
	}
	defaults := func(m map[string]any) string {
		if v, ok := m["default"]; ok {
			return flow(v)
		}
		return "standard"
	}
	if defaults(baseLinters) != defaults(headLinters) {
		weaken("lint の default の変更: linters.default: %s", defaults(baseLinters))
	}
	for _, linter := range added(scalars(headLinters["enable"]), scalars(baseLinters["enable"])) {
		weaken("lint の有効化の削除: linters.enable[]: %s", linter)
	}
	for _, linter := range added(scalars(baseLinters["disable"]), scalars(headLinters["disable"])) {
		weaken("lint の除外の追加: linters.disable[]: %s", linter)
	}

	baseEx, headEx := child(baseLinters, "exclusions"), child(headLinters, "exclusions")
	for _, key := range slices.Sorted(maps.Keys(mergeKeys(baseEx, headEx))) {
		switch key {
		case "generated":
			mode := func(m map[string]any) int {
				if v, ok := m[key]; ok {
					if i := slices.Index(generatedModes, flow(v)); i >= 0 {
						return i
					}
					return len(generatedModes) // unknown: treat as the loosest
				}
				return slices.Index(generatedModes, "lax")
			}
			if mode(headEx) > mode(baseEx) {
				weaken("lint の除外の拡大: linters.exclusions.generated: %s → %s", flow(baseEx[key]), flow(headEx[key]))
			}
		case "paths", "presets":
			for _, item := range added(scalars(baseEx[key]), scalars(headEx[key])) {
				weaken("lint の除外の追加: linters.exclusions.%s: %s", key, item)
			}
		case "paths-except":
			for _, item := range added(scalars(headEx[key]), scalars(baseEx[key])) {
				weaken("lint の除外の拡大: linters.exclusions.paths-except から削除: %s", item)
			}
		case "rules":
			baseRules, _ := baseEx[key].([]any)
			headRules, _ := headEx[key].([]any)
		rules:
			for _, rule := range headRules {
				h, ok := rule.(map[string]any)
				if ok {
					for _, old := range baseRules {
						if b, ok := old.(map[string]any); ok && narrowerRule(h, b) {
							continue rules
						}
					}
				}
				weaken("lint の除外ルールの追加または拡大: %s", flow(rule))
			}
		case "warn-unused":
		default:
			if !reflect.DeepEqual(baseEx[key], headEx[key]) {
				weaken("lint の linters.exclusions.%s の変更", key)
			}
		}
	}

	// Settings of a linter the base did not run can be added freely. With
	// default all, fast or an unknown value any linter may have been running.
	active := scalars(baseLinters["enable"])
	if defaults(baseLinters) == "standard" {
		active = append(active, standardLinters...)
	}
	allActive := defaults(baseLinters) != "standard" && defaults(baseLinters) != "none"
	var beforeLeaves, afterLeaves []string
	settingLeaves("", baseLinters["settings"], &beforeLeaves)
	settingLeaves("", headLinters["settings"], &afterLeaves)
	for _, leaf := range added(afterLeaves, beforeLeaves) {
		path, item, isItem := settingPath(leaf)
		if isItem && (relaxingSetting(path) || strings.HasPrefix(item, "-")) {
			continue // removing an exclusion or an opt-out tightens
		}
		weaken("lint の設定の削除・変更: linters.settings.%s", leaf)
	}
	for _, leaf := range added(beforeLeaves, afterLeaves) {
		linter, _, _ := strings.Cut(leaf, ".")
		if !allActive && !slices.Contains(active, linter) {
			continue
		}
		path, item, isItem := settingPath(leaf)
		last := path[strings.LastIndex(path, ".")+1:]
		if isItem && (last == "checks" || last == "enable") && !strings.HasPrefix(item, "-") {
			continue // more checks
		}
		if relaxingSetting(path) {
			weaken("lint の除外の追加: linters.settings.%s", leaf)
		} else {
			weaken("lint の設定の追加: linters.settings.%s", leaf)
		}
	}
	return weak
}

// settingPath splits a settings leaf into its key path and its value,
// reporting whether the value is a list item.
func settingPath(leaf string) (path, value string, item bool) {
	if path, value, item = strings.Cut(leaf, "[]: "); item {
		return path, value, true
	}
	path, value, _ = strings.Cut(leaf, ": ")
	return path, value, false
}

func mergeKeys(a, b map[string]any) map[string]any {
	out := maps.Clone(a)
	if out == nil {
		out = map[string]any{}
	}
	maps.Copy(out, b)
	return out
}
