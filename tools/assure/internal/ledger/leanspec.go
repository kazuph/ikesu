package ledger

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// leanDecl is one top-level command of a Lean source: the command line and
// every following line up to the next command, including blank lines and
// indented or unrecognized continuation lines. Blank lines and column-0
// line comments at its end belong to the gap before the next command and
// are not part of it.
type leanDecl struct {
	kind, name, text string
}

// leanCommands are the keywords that start a top-level command at column 0.
// A column-0 line that starts with anything else continues the previous
// command, so editing it changes that command.
var leanCommands = map[string]bool{
	"def": true, "theorem": true, "lemma": true, "abbrev": true, "structure": true, "inductive": true,
	"example": true, "class": true, "instance": true, "namespace": true, "end": true, "section": true,
	"open": true, "variable": true, "universe": true, "import": true, "mutual": true, "deriving": true,
	"export": true, "local": true, "scoped": true, "attribute": true, "set_option": true, "axiom": true,
	"opaque": true, "notation": true, "macro": true, "syntax": true, "macro_rules": true, "elab": true,
	"infix": true, "infixl": true, "infixr": true, "prefix": true, "postfix": true, "initialize": true,
	"omit": true, "include": true, "noncomputable": true, "unif_hint": true,
}

// leanAddable are the commands a specification may gain without changing
// the meaning of the existing ones, as long as their names do not shadow a
// name the existing declarations use.
var leanAddable = map[string]bool{
	"def": true, "theorem": true, "lemma": true, "abbrev": true, "structure": true, "inductive": true, "example": true,
}

var leanCommandLine = regexp.MustCompile(`^(?:@\[[^\]]*\]\s*)?(?:(?:private|protected|noncomputable|partial|unsafe|nonrec)\s+)*([A-Za-z_]+)(?:\s+([^\s:({\[⦃]+))?`)

func leanCommandStart(line string) (kind, name string, ok bool) {
	m := leanCommandLine.FindStringSubmatch(line)
	if m == nil || !leanCommands[m[1]] {
		return "", "", false
	}
	return m[1], m[2], true
}

func leanChunks(data []byte) []leanDecl {
	var out []leanDecl
	var current []string
	kind, name := "preamble", ""
	flush := func() {
		end := len(current)
		for end > 0 && (strings.TrimSpace(current[end-1]) == "" || strings.HasPrefix(current[end-1], "--")) {
			end--
		}
		if end > 0 {
			out = append(out, leanDecl{kind, name, strings.Join(current[:end], "\n")})
		}
	}
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if k, n, ok := leanCommandStart(line); ok {
			flush()
			kind, name, current = k, n, []string{line}
			continue
		}
		current = append(current, line)
	}
	flush()
	return out
}

// leanStatement returns the full declaration of a named proposition.
func leanStatement(spec []byte, statement string) (string, error) {
	var found []string
	for _, decl := range leanChunks(spec) {
		if decl.kind == "def" && strings.HasPrefix(decl.text, "def "+statement+" : Prop := ") {
			found = append(found, decl.text)
		}
	}
	if len(found) != 1 {
		return "", fmt.Errorf("%s: expected one declaration for %s", leanSpecFile, statement)
	}
	return found[0], nil
}

var leanProjectImport = regexp.MustCompile(`^import\s+(IkesuLayout(?:\.[A-Za-z_][A-Za-z0-9_]*)+)\s*$`)

// leanSpecClosure reads the specification file and every project file it
// imports, directly or not: the sources the theorem statements depend on.
func leanSpecClosure(read func(string) ([]byte, error)) (map[string][]leanDecl, error) {
	files := make(map[string][]leanDecl)
	queue := []string{leanSpecFile}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if _, seen := files[name]; seen {
			continue
		}
		data, err := read(name)
		if errors.Is(err, fs.ErrNotExist) {
			files[name] = nil // an import of a missing file: nothing to compare
			continue
		}
		if err != nil {
			return nil, err
		}
		files[name] = leanChunks(data)
		for _, decl := range files[name] {
			if m := leanProjectImport.FindStringSubmatch(decl.text); decl.kind == "import" && m != nil {
				queue = append(queue, leanRoot+strings.ReplaceAll(m[1], ".", "/")+".lean")
			}
		}
	}
	return files, nil
}

var leanIdentifier = regexp.MustCompile(`[\pL_][\pL\pN_'!?.]*`)

func leanHeader(decl leanDecl) string {
	line, _, _ := strings.Cut(decl.text, "\n")
	if runes := []rune(line); len(runes) > 80 {
		line = string(runes[:80]) + "…"
	}
	return line
}

// LeanSpecChanges compares the Lean specification (Spec.lean and the
// project files it imports) between two trees. Each declaration of the base
// must remain, verbatim and in the same order: a changed or removed
// declaration, including a definition a statement uses (WF, Tiles, NewWF),
// changes what the theorems claim. A new def, theorem, lemma, abbrev,
// structure, inductive or example is recorded, unless its name is one the
// base declarations use (it could shadow the definition they meant). Any
// other new command (import, open, instance, namespace, ...) can change how
// the existing declarations elaborate, so it weakens.
func LeanSpecChanges(base, head func(string) ([]byte, error)) (weak, recorded []string, err error) {
	if _, err := base(leanSpecFile); errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil // the base predates the Lean specification
	}
	before, err := leanSpecClosure(base)
	if err != nil {
		return nil, nil, fmt.Errorf("base Lean specification: %w", err)
	}
	used := make(map[string]bool)
	for _, decls := range before {
		for _, decl := range decls {
			for _, id := range leanIdentifier.FindAllString(decl.text, -1) {
				for part := range strings.SplitSeq(id, ".") {
					used[part] = true
				}
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(before)) {
		data, err := head(name)
		if errors.Is(err, fs.ErrNotExist) {
			if before[name] != nil {
				weak = append(weak, "Lean 仕様ファイルの削除: "+name)
			}
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		old, next := before[name], leanChunks(data)
		var added []leanDecl
		matched := 0
		for _, decl := range next {
			if matched < len(old) && decl.text == old[matched].text {
				matched++
				continue
			}
			added = append(added, decl)
		}
		if matched < len(old) {
			remaining := make(map[string]int)
			for _, decl := range next {
				remaining[decl.text]++
			}
			reported := false
			for _, decl := range old {
				if remaining[decl.text] > 0 {
					remaining[decl.text]--
					continue
				}
				reported = true
				weak = append(weak, fmt.Sprintf("Lean 仕様の宣言の変更または削除: %s: %s", name, leanHeader(decl)))
			}
			if !reported {
				weak = append(weak, "Lean 仕様の宣言の順序の変更: "+name)
			}
			continue
		}
		for _, decl := range added {
			short := decl.name[strings.LastIndex(decl.name, ".")+1:]
			switch {
			case !leanAddable[decl.kind]:
				weak = append(weak, fmt.Sprintf("Lean 仕様への宣言以外のコマンドの追加: %s: %s", name, leanHeader(decl)))
			case short != "" && used[short]:
				weak = append(weak, fmt.Sprintf("Lean 仕様の既存の宣言が使う名前と重なる宣言の追加: %s: %s", name, leanHeader(decl)))
			default:
				recorded = append(recorded, fmt.Sprintf("Lean 仕様の宣言の追加: %s: %s", name, leanHeader(decl)))
			}
		}
	}
	return weak, recorded, nil
}
