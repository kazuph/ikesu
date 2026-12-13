package ledger

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

func Markdown(l Ledger) []byte {
	var out strings.Builder
	fmt.Fprintln(&out, "# 信頼台帳")
	fmt.Fprintln(&out, "\nこのファイルは TRUST_LEDGER.json から生成されます。")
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
	for _, target := range slices.Sorted(maps.Keys(l.DiscardedErrors)) {
		entries := l.DiscardedErrors[target]
		fmt.Fprintf(&out, "\n<details><summary>捨てた戻り値 %s (%d 件)</summary>\n\n", target, len(entries))
		fmt.Fprintln(&out, "| ファイル | 宣言 | 通番 | 右辺 |\n| --- | --- | ---: | --- |")
		for _, e := range entries {
			row(&out, e.Path, e.Decl, fmt.Sprint(e.Ordinal), e.Text)
		}
		fmt.Fprintln(&out, "\n</details>")
	}
	for _, target := range slices.Sorted(maps.Keys(l.Ratchet)) {
		findings := l.Ratchet[target]
		fmt.Fprintf(&out, "\n<details><summary>解析診断 %s (%d 指紋)</summary>\n\n", target, len(findings))
		fmt.Fprintln(&out, "| 解析器 | パッケージ | 宣言 | 指紋 | 件数 | 診断 |\n| --- | --- | --- | --- | ---: | --- |")
		for _, f := range findings {
			row(&out, f.Analyzer, f.Package, f.Function, f.Fingerprint, fmt.Sprint(f.Count), f.Message)
		}
		fmt.Fprintln(&out, "\n</details>")
	}
	fmt.Fprintf(&out, "\n## 有界全数検査 (%d 件)\n", len(l.Checks))
	for _, b := range l.Checks {
		fmt.Fprintf(&out, "\n- %s (%s) %s。深さ %d、遷移 %d、除外 %d、定義域 %v、有効遷移 %v。\n",
			b.Name, b.Path, b.Claim, b.Depth, b.WantCases, b.WantAssumed, b.Domain, b.WantPerAction)
	}
	for _, pkg := range slices.Sorted(maps.Keys(l.Specs)) {
		hash := l.Specs[pkg]
		fmt.Fprintf(&out, "\n- %s `%s`\n", pkg, hash.SHA256)
		for _, name := range hash.Files {
			fmt.Fprintf(&out, "  - %s\n", name)
		}
	}
	return []byte(out.String())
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
