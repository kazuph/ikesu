package ledger

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

type Changes struct {
	Expansion   []string
	Improvement []string
}

func (c *Changes) compareCounts(category string, base, head map[string]int) {
	for _, key := range slices.Sorted(maps.Keys(head)) {
		if increase := head[key] - base[key]; increase > 0 {
			c.Expansion = append(c.Expansion, fmt.Sprintf("%s +%d: %s", category, increase, key))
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

func Compare(base, head Ledger, changedTCB []string) Changes {
	var c Changes
	for _, name := range changedTCB {
		c.Expansion = append(c.Expansion, "TCB パス変更: "+name)
	}
	if base.Schema != head.Schema {
		c.Expansion = append(c.Expansion, fmt.Sprintf("移行の審査: schema %d → %d", base.Schema, head.Schema))
	}
	c.compareCounts("例外", counts(base.EscapeHatches, entryKey), counts(head.EscapeHatches, entryKey))
	for _, target := range append([]string{"all"}, Targets...) {
		c.compareCounts("捨てた戻り値 "+target, counts(base.DiscardedErrors[target], entryKey), counts(head.DiscardedErrors[target], entryKey))
		c.compareCounts("解析診断 "+target, findingCounts(base.Ratchet[target]), findingCounts(head.Ratchet[target]))
	}
	for _, target := range Targets {
		for pkg, files := range base.VetCoverage[target] {
			current, ok := head.VetCoverage[target][pkg]
			if !ok {
				c.Expansion = append(c.Expansion, "vet 対象パッケージの削除 "+target+": "+pkg)
				continue
			}
			present := make(map[string]bool, len(current))
			for _, file := range current {
				present[file] = true
			}
			for _, file := range files {
				if !present[file] {
					c.Expansion = append(c.Expansion, "vet 対象ファイルの削除 "+target+": "+pkg+" "+file)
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
	c.compareCounts("checklocks 抑制", counts(oldSuppressions, lockKey), counts(newSuppressions, lockKey))
	c.compareCounts("checklocks 保護の縮小", counts(newProtection, lockKey), counts(oldProtection, lockKey))
	after := make(map[[2]string]Bound)
	for _, b := range head.Checks {
		after[[2]string{b.Package, b.Name}] = b
	}
	for _, old := range base.Checks {
		b, ok := after[[2]string{old.Package, old.Name}]
		label := "有界全数検査 " + old.Package + " " + old.Name
		if !ok {
			c.Expansion = append(c.Expansion, label+" の削除")
			continue
		}
		if b.Depth < old.Depth || b.WantCases < old.WantCases || b.Claim != old.Claim || b.WantAssumed > old.WantAssumed {
			c.Expansion = append(c.Expansion, label+" の深さ・遷移数・主張・除外数の変更")
		}
		for action, count := range old.WantPerAction {
			if b.WantPerAction[action] < count {
				c.Expansion = append(c.Expansion, fmt.Sprintf("%s の行動 %q の件数減少", label, action))
			}
		}
	}
	if base.LeanDifferentialTransitions != head.LeanDifferentialTransitions {
		c.Expansion = append(c.Expansion, fmt.Sprintf("Lean 差分テストの有界遷移数変更: %d → %d",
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
			c.Expansion = append(c.Expansion, "Lean 定理の追加: "+p.Theorem)
		}
	}
	for _, old := range base.Lean {
		next, ok := leanHead[old.Theorem]
		switch {
		case !ok:
			c.Expansion = append(c.Expansion, "Lean 定理の削除: "+old.Theorem)
		case next.StatementSHA256 != old.StatementSHA256 || !slices.Equal(next.Axioms, old.Axioms):
			c.Expansion = append(c.Expansion, "Lean 定理の命題または使用公理の変更: "+old.Theorem)
		}
	}
	if base.TCB.ToolInputs.SHA256 != head.TCB.ToolInputs.SHA256 || base.TCB.Go != head.TCB.Go || !maps.Equal(base.TCB.FileHashes, head.TCB.FileHashes) || !maps.Equal(base.TCB.Gates, head.TCB.Gates) {
		c.Expansion = append(c.Expansion, "TCB ハッシュまたは設定変更")
	}
	if base.Assumptions != head.Assumptions {
		c.Expansion = append(c.Expansion, "仮定のハッシュ変更")
	}
	for pkg, hash := range base.Specs {
		if head.Specs[pkg].SHA256 != hash.SHA256 {
			c.Expansion = append(c.Expansion, "仕様パッケージのハッシュ変更: "+pkg)
		}
	}
	for pkg := range head.Specs {
		if _, exists := base.Specs[pkg]; !exists {
			c.Expansion = append(c.Expansion, "仕様パッケージの追加: "+pkg)
		}
	}
	slices.Sort(c.Expansion)
	slices.Sort(c.Improvement)
	return c
}

func (c Changes) Digest() (string, error) {
	data, err := json.Marshal(c.Expansion)
	if err != nil {
		return "", err
	}
	return sha(data), nil
}

func (c Changes) Summary() string {
	if len(c.Expansion)+len(c.Improvement) == 0 {
		return "信頼面の差分なし\n"
	}
	var out strings.Builder
	fmt.Fprintln(&out, "| 判定 | 項目 |\n| --- | --- |")
	for _, change := range c.Expansion {
		row(&out, "拡大", change)
	}
	for _, change := range c.Improvement {
		row(&out, "改善", change)
	}
	return out.String()
}
