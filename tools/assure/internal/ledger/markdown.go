package ledger

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

func (s *Scan) Markdown() []byte {
	l := s.Ledger
	var out strings.Builder
	fmt.Fprintln(&out, "# 信頼台帳")
	fmt.Fprintln(&out, "\nこの要約は [正本の JSON](TRUST_LEDGER.json) から生成されます。")
	fmt.Fprintln(&out, "\n"+l.Promise+"\n\n"+l.Scope)
	fmt.Fprintf(&out, "\n## 信頼する基盤\n\nGo %s、スキーマ %d\n\n", l.TCB.Go, l.Schema)
	fmt.Fprintln(&out, "| ゲート | 強制場所 |\n| --- | --- |")
	for _, gate := range slices.Sorted(maps.Keys(l.TCB.Gates)) {
		row(&out, gate, l.TCB.Gates[gate])
	}
	fmt.Fprintf(&out, "\n基盤全体の SHA-256 は `%s`。仮定の SHA-256 は `%s`。\n", l.TCB.ToolInputs.SHA256, l.Assumptions)
	for _, key := range slices.Sorted(maps.Keys(l.TCB.FileHashes)) {
		fmt.Fprintf(&out, "\n- %s `%s`", key, l.TCB.FileHashes[key])
	}
	fmt.Fprintln(&out, "\n\n<details><summary>基盤ハッシュのファイル一覧</summary>")
	for _, file := range l.TCB.ToolInputs.Files {
		fmt.Fprintf(&out, "\n- %s", file)
	}
	fmt.Fprintln(&out, "\n\n</details>")
	fmt.Fprintf(&out, "\n## 例外と監査対象 (%d 件)\n\n", len(l.EscapeHatches))
	fmt.Fprintln(&out, "| 種類 | ファイル | 宣言 | 通番 | 内容 |\n| --- | --- | --- | ---: | --- |")
	for _, e := range l.EscapeHatches {
		row(&out, e.Kind, e.Path, e.Decl, fmt.Sprint(e.Ordinal), e.Text)
	}
	fmt.Fprintf(&out, "\n## checklocks 注釈 (%d 件)\n\n", len(l.Checklocks))
	fmt.Fprintln(&out, "| パッケージ | 型または宣言 | フィールド | 種類 | ロック | ファイル |\n| --- | --- | --- | --- | --- | --- |")
	for _, lock := range l.Checklocks {
		row(&out, lock.Package, lock.Type, lock.Field, lock.Kind, lock.Lock, lock.Path)
	}
	s.writePackageSummary(&out)
	fmt.Fprintf(&out, "\n## 有界全数検査 (%d 件)\n", len(l.Checks))
	for _, b := range l.Checks {
		fmt.Fprintf(&out, "\n- %s (%s) %s。深さ %d、遷移 %d、除外 %d、定義域 %v、有効遷移 %v。\n",
			b.Name, b.Path, b.Claim, b.Depth, b.WantCases, b.WantAssumed, b.Domain, b.WantPerAction)
	}
	for _, pkg := range slices.Sorted(maps.Keys(l.Specs)) {
		if pkg == leanSpec {
			continue
		}
		hash := l.Specs[pkg]
		fmt.Fprintf(&out, "\n- %s（テスト %d ファイル） `%s`\n", pkg, len(hash.Files), hash.SHA256)
	}
	if len(l.Lean) > 0 {
		fmt.Fprintf(&out, "\n## Lean 4 の定理 (%d 件)\n\n", len(l.Lean))
		spec := l.Specs[leanSpec]
		fmt.Fprintf(&out, "Lean ソース全体とビルド設定の SHA-256 は `%s`。\n\n", spec.SHA256)
		fmt.Fprintf(&out, "Lean 差分テスト専用の有界全数検査は %d 遷移。\n\n", l.LeanDifferentialTransitions)
		fmt.Fprintln(&out, "| 定理 | 使用公理 | ツールチェーン | 証明ファイル SHA-256 | 命題 SHA-256 |\n| --- | --- | --- | --- | --- |")
		for _, p := range l.Lean {
			row(&out, p.Theorem, strings.Join(p.Axioms, ", "), p.Toolchain, p.FileSHA256, p.StatementSHA256)
		}
	}
	return []byte(out.String())
}

type targetCounts struct {
	discarded, fingerprints, diagnostics int
}

func (s *Scan) writePackageSummary(out *strings.Builder) {
	fmt.Fprintln(out, "\n## パッケージ別の捨てた戻り値と解析診断")
	for _, target := range Targets {
		files := make(map[string]bool)
		for _, analyzed := range s.Ledger.VetCoverage[target] {
			for _, file := range analyzed {
				files[file] = true
			}
		}
		fmt.Fprintf(out, "\n- %s の解析対象は %d パッケージ（テスト構成を含む）、%d ファイル。\n",
			target, len(s.Ledger.VetCoverage[target]), len(files))
	}
	fmt.Fprintln(out, "\n全タグの列は構文走査で見つかった単独代入と変数宣言で呼び出し結果を `_` に捨てた件数です。対象別の破棄は型検査で見つかった複数代入・複数変数宣言の error 結果です。指紋は診断の種類数、診断は重複も含む総件数です。")
	fmt.Fprintln(out, "\n| パッケージ | 全タグ 単独破棄 | linux/amd64 破棄 | 同 指紋 | 同 診断 | darwin/arm64 破棄 | 同 指紋 | 同 診断 |")
	fmt.Fprintln(out, "| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |")

	packages := make(map[string]bool)
	standalone := make(map[string]int)
	for _, entry := range s.Ledger.DiscardedErrors["all"] {
		pkg := packagePath(s.module, entry.Path)
		packages[pkg] = true
		standalone[pkg]++
	}
	byTarget := make(map[string]map[string]targetCounts)
	totals := make(map[string]targetCounts)
	for _, target := range Targets {
		byTarget[target] = make(map[string]targetCounts)
		total := targetCounts{}
		for _, entry := range s.Ledger.DiscardedErrors[target] {
			pkg := packagePath(s.module, entry.Path)
			packages[pkg] = true
			counts := byTarget[target][pkg]
			counts.discarded++
			total.discarded++
			byTarget[target][pkg] = counts
		}
		for _, finding := range s.Ledger.Ratchet[target] {
			packages[finding.Package] = true
			counts := byTarget[target][finding.Package]
			counts.fingerprints++
			counts.diagnostics += finding.Count
			total.fingerprints++
			total.diagnostics += finding.Count
			byTarget[target][finding.Package] = counts
		}
		totals[target] = total
	}
	writeRow := func(pkg string, single int, linux, darwin targetCounts) {
		row(out, pkg, fmt.Sprint(single), fmt.Sprint(linux.discarded), fmt.Sprint(linux.fingerprints), fmt.Sprint(linux.diagnostics),
			fmt.Sprint(darwin.discarded), fmt.Sprint(darwin.fingerprints), fmt.Sprint(darwin.diagnostics))
	}
	for _, pkg := range slices.Sorted(maps.Keys(packages)) {
		writeRow(pkg, standalone[pkg], byTarget["linux/amd64"][pkg], byTarget["darwin/arm64"][pkg])
	}
	writeRow("合計", len(s.Ledger.DiscardedErrors["all"]), totals["linux/amd64"], totals["darwin/arm64"])
}

func row(out *strings.Builder, fields ...string) {
	fmt.Fprint(out, "|")
	for _, field := range fields {
		// Render source as text even when it contains HTML or Markdown.
		field = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "|", "&#124;", "`", "&#96;", "\n", "<br>").Replace(field)
		fmt.Fprintf(out, " %s |", field)
	}
	fmt.Fprintln(out)
}
