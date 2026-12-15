package ledger

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Changes classifies what a PR changes in the trust ledger. CI decides
// alone: a change that weakens what is verified fails the audit, and every
// other change is recorded in the summary and the ledger. No comment, label
// or person can let a weakening through.
type Changes struct {
	Weakening   []string // fails the audit
	Recorded    []string // passes, listed for the record
	Improvement []string
}

func (c *Changes) weaken(item string) { c.Weakening = append(c.Weakening, item) }
func (c *Changes) record(item string) { c.Recorded = append(c.Recorded, item) }

// compareCounts lists increases as weakening when weak(key) holds, and as
// recorded changes otherwise.
func (c *Changes) compareCounts(category string, base, head map[string]int, weak func(key string) bool) {
	for _, key := range slices.Sorted(maps.Keys(head)) {
		if increase := head[key] - base[key]; increase > 0 {
			item := fmt.Sprintf("%s +%d: %s", category, increase, key)
			if weak(key) {
				c.weaken(item)
			} else {
				c.record(item)
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(base)) {
		if decrease := base[key] - head[key]; decrease > 0 {
			c.Improvement = append(c.Improvement, fmt.Sprintf("%s -%d: %s", category, decrease, key))
		}
	}
}

func counts[T any](items []T, key func(T) string) map[string]int {
	result := make(map[string]int)
	for _, item := range items {
		result[key(item)]++
	}
	return result
}

func entryKey(e Entry) string {
	return fmt.Sprintf("%s %s %s %q", e.Kind, e.Path, e.Decl, e.Text)
}

func lockKey(l Lock) string {
	return fmt.Sprintf("%s %s %s.%s %s %q", l.Path, l.Package, l.Type, l.Field, l.Kind, l.Lock)
}

func suppressed(l Lock) bool {
	switch l.Kind {
	case "checklocksignore", "checklocksforce", "checklocksfail":
		return true
	}
	return false
}

func findingCounts(list []Finding) map[string]int {
	result := make(map[string]int)
	for _, f := range list {
		key := fmt.Sprintf("%s %s %s %s", f.Analyzer, f.Package, f.Function, f.Fingerprint)
		result[key] += f.Count
	}
	return result
}

// silencing lists the escape hatches that switch a check off instead of
// explaining code the checks cannot see into.
var silencing = []string{"nolint ", "nosec ", "lint-ignore ", "exhaustive-ignore "}

func silences(key string) bool {
	for _, prefix := range silencing {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

func never(string) bool  { return false }
func always(string) bool { return true }

// Compare classifies the change from base to head. present reports whether
// a repository path exists in the head tree, so dropping a deleted file from
// vet is not mistaken for hiding it.
func Compare(base, head Ledger, changedTCB []string, present func(path string) bool) Changes {
	var c Changes
	for _, name := range changedTCB {
		c.record("TCB パス変更: " + name)
	}
	if base.Schema != head.Schema {
		c.record(fmt.Sprintf("schema の変更: %d → %d", base.Schema, head.Schema))
	}
	c.compareCounts("例外", counts(base.EscapeHatches, entryKey), counts(head.EscapeHatches, entryKey), silences)
	for _, target := range append([]string{"all"}, Targets...) {
		c.compareCounts("捨てた戻り値 "+target, counts(base.DiscardedErrors[target], entryKey), counts(head.DiscardedErrors[target], entryKey), never)
		c.compareCounts("解析診断 "+target, findingCounts(base.Ratchet[target]), findingCounts(head.Ratchet[target]), never)
	}
	for _, target := range Targets {
		for pkg, files := range base.VetCoverage[target] {
			vetted := make(map[string]bool)
			for _, file := range head.VetCoverage[target][pkg] {
				vetted[file] = true
			}
			for _, file := range files {
				if vetted[file] {
					continue
				}
				item := "vet 対象ファイルの削除 " + target + ": " + pkg + " " + file
				if present(file) {
					c.weaken(item + "（ファイルは残っている）")
				} else {
					c.record(item + "（ファイルごと削除）")
				}
			}
		}
	}
	var oldProtection, newProtection, oldSuppressions, newSuppressions []Lock
	for _, l := range base.Checklocks {
		if suppressed(l) {
			oldSuppressions = append(oldSuppressions, l)
		} else {
			oldProtection = append(oldProtection, l)
		}
	}
	for _, l := range head.Checklocks {
		if suppressed(l) {
			newSuppressions = append(newSuppressions, l)
		} else {
			newProtection = append(newProtection, l)
		}
	}
	c.compareCounts("checklocks 抑制", counts(oldSuppressions, lockKey), counts(newSuppressions, lockKey), always)
	c.compareCounts("checklocks 保護の縮小", counts(newProtection, lockKey), counts(oldProtection, lockKey), always)
	after := make(map[[2]string]Bound)
	for _, b := range head.Checks {
		after[[2]string{b.Package, b.Name}] = b
	}
	for _, old := range base.Checks {
		b, ok := after[[2]string{old.Package, old.Name}]
		label := "有界全数検査 " + old.Package + " " + old.Name
		if !ok {
			c.weaken(label + " の削除")
			continue
		}
		if b.Depth < old.Depth || b.WantCases < old.WantCases || b.Claim != old.Claim || b.WantAssumed > old.WantAssumed {
			c.weaken(label + " の深さ・遷移数・主張・除外数の変更")
		}
		for action, count := range old.WantPerAction {
			if b.WantPerAction[action] < count {
				c.weaken(fmt.Sprintf("%s の行動 %q の件数減少", label, action))
			}
		}
	}
	switch {
	case head.LeanDifferentialTransitions < base.LeanDifferentialTransitions:
		c.weaken(fmt.Sprintf("Lean 差分テストの有界遷移数の減少: %d → %d",
			base.LeanDifferentialTransitions, head.LeanDifferentialTransitions))
	case head.LeanDifferentialTransitions > base.LeanDifferentialTransitions:
		c.record(fmt.Sprintf("Lean 差分テストの有界遷移数の増加: %d → %d",
			base.LeanDifferentialTransitions, head.LeanDifferentialTransitions))
	}
	leanHead := make(map[string]LeanProof, len(head.Lean))
	for _, p := range head.Lean {
		leanHead[p.Theorem] = p
	}
	leanBase := make(map[string]bool, len(base.Lean))
	for _, old := range base.Lean {
		leanBase[old.Theorem] = true
	}
	for _, p := range head.Lean {
		if !leanBase[p.Theorem] {
			// The assure job proves it against the kernel with allowed axioms.
			c.record("Lean 定理の追加: " + p.Theorem)
		}
	}
	for _, old := range base.Lean {
		next, ok := leanHead[old.Theorem]
		switch {
		case !ok:
			c.weaken("Lean 定理の削除: " + old.Theorem)
		case next.StatementSHA256 != old.StatementSHA256:
			c.weaken("Lean 定理の命題の変更: " + old.Theorem)
		case !slices.Equal(next.Axioms, old.Axioms):
			// Every axiom is still on the allowlist; the proof changed route.
			c.record("Lean 定理の使用公理の変更: " + old.Theorem)
		}
	}
	if base.TCB.ToolInputs.SHA256 != head.TCB.ToolInputs.SHA256 || base.TCB.Go != head.TCB.Go || !maps.Equal(base.TCB.FileHashes, head.TCB.FileHashes) || !maps.Equal(base.TCB.Gates, head.TCB.Gates) {
		c.record("TCB ハッシュまたは設定変更")
	}
	if base.Assumptions != head.Assumptions {
		c.record("仮定のハッシュ変更")
	}
	for _, pkg := range slices.Sorted(maps.Keys(base.Specs)) {
		next, ok := head.Specs[pkg]
		switch {
		case !ok:
			c.weaken("仕様パッケージの削除: " + pkg)
		case next.SHA256 != base.Specs[pkg].SHA256:
			// The tests run in CI; removing evidence the coverage ledger
			// names fails the coverage check.
			c.record("仕様パッケージのハッシュ変更: " + pkg)
		}
	}
	for pkg := range head.Specs {
		if _, exists := base.Specs[pkg]; !exists {
			c.record("仕様パッケージの追加: " + pkg)
		}
	}
	slices.Sort(c.Weakening)
	slices.Sort(c.Recorded)
	slices.Sort(c.Improvement)
	return c
}

func (c Changes) Summary() string {
	if len(c.Weakening)+len(c.Recorded)+len(c.Improvement) == 0 {
		return "信頼面の差分なし\n"
	}
	var out strings.Builder
	fmt.Fprintln(&out, "| 判定 | 項目 |\n| --- | --- |")
	for _, change := range c.Weakening {
		row(&out, "弱める（不可）", change)
	}
	for _, change := range c.Recorded {
		row(&out, "記録", change)
	}
	for _, change := range c.Improvement {
		row(&out, "改善", change)
	}
	return out.String()
}
