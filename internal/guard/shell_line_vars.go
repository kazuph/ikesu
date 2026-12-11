package guard

import (
	"regexp"

	"mvdan.cc/sh/v3/syntax"
)

// lineAssignment is a shell variable set by a plain top-level assignment of
// the line, such as R=/path in "R=/path; git -C $R push". Commands after it
// in the same line expand $R to the value, like the shell does.
type lineAssignment struct {
	value string
	after uint // the assignment ends here; only later commands see it
}

// lineAssignments collects variables the shell is sure to hold when a later
// command of the line runs. A variable counts only when all of these hold:
//   - It is set exactly once in the line, by a whole top-level statement or by
//     the first command of a top-level && / || chain (both always run, in the
//     current shell).
//   - The value is a plain literal made of path-like characters, so splitting
//     and file-name expansion leave it one unchanged word in bash and zsh.
//   - The shell had no variable of that name before the line (no attributes
//     such as nameref, array or integer can apply), and IFS is the default.
//   - The line runs no code the guard cannot see (eval, source, functions and
//     their calls, traps, declarations, read, arithmetic, ${X:=} and similar).
//
// Anything else leaves the variable unresolved, as before.
//
// It also returns the names the line sets in the shell in any other way. A
// later command must not expand such a name to the value from before the line.
func lineAssignments(i Input, tree *syntax.File) (map[string]lineAssignment, map[string]bool) {
	if i.runtimeLine || i.scriptBody {
		return nil, nil
	}
	clobbered := map[string]bool{}
	syntax.Walk(tree, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.CallExpr:
			if len(n.Args) == 0 {
				for _, a := range n.Assigns {
					if a.Name != nil {
						clobbered[a.Name.Value] = true
					}
				}
			}
		case *syntax.DeclClause:
			for _, a := range n.Args {
				if a.Name != nil {
					clobbered[a.Name.Value] = true
				}
			}
		case *syntax.ForClause:
			if it, ok := n.Loop.(*syntax.WordIter); ok && it.Name != nil {
				clobbered[it.Name.Value] = true
			}
		case *syntax.ParamExp:
			if n.Exp != nil && n.Param != nil && (n.Exp.Op == syntax.AssignUnset || n.Exp.Op == syntax.AssignUnsetOrNull) {
				clobbered[n.Param.Value] = true
			}
		}
		return true
	})
	if ifs, set := i.shellExpansionValues()["IFS"]; set && ifs != " \t\n" || clobbered["IFS"] {
		return nil, clobbered
	}
	tracked := map[*syntax.Assign]*syntax.CallExpr{}
	var trackedOrder []*syntax.Assign
	for _, top := range tree.Stmts {
		stmt := top
		for !stmt.Background && !stmt.Coprocess && !stmt.Negated {
			bin, ok := stmt.Cmd.(*syntax.BinaryCmd)
			if !ok || bin.Op != syntax.AndStmt && bin.Op != syntax.OrStmt {
				break
			}
			stmt = bin.X
		}
		if stmt.Background || stmt.Coprocess || stmt.Negated {
			continue
		}
		call, ok := stmt.Cmd.(*syntax.CallExpr)
		if !ok || len(call.Args) != 0 || len(call.Assigns) == 0 {
			continue
		}
		for _, a := range call.Assigns {
			tracked[a] = call
			trackedOrder = append(trackedOrder, a)
		}
	}
	if len(tracked) == 0 {
		return nil, clobbered
	}
	assigned := map[string]int{}
	poisoned := map[string]bool{}
	opaque := false
	syntax.Walk(tree, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.Assign:
			if n.Name != nil {
				assigned[n.Name.Value]++
			}
		case *syntax.ForClause:
			if it, ok := n.Loop.(*syntax.WordIter); ok && it.Name != nil {
				poisoned[it.Name.Value] = true
			} else {
				opaque = true // C-style loops assign in arithmetic
			}
		case *syntax.ArithmExp, *syntax.ArithmCmd, *syntax.LetClause, *syntax.FuncDecl, *syntax.DeclClause, *syntax.CoprocClause:
			opaque = true
		case *syntax.ParamExp:
			if n.Exp != nil && n.Param != nil && (n.Exp.Op == syntax.AssignUnset || n.Exp.Op == syntax.AssignUnsetOrNull) {
				poisoned[n.Param.Value] = true
			}
		case *syntax.CallExpr:
			if len(n.Args) > 0 {
				name, ok := claudeLiteral(n.Args[0])
				if !ok || i.shellFunctions[name] || has([]string{"eval", "source", ".", "read", "readarray", "mapfile", "getopts", "printf", "unset", "trap", "typeset", "declare", "local", "export", "readonly", "let", "builtin", "command", "exec", "vared", "zparseopts", "select", "print", "enable", "emulate", "setopt", "unsetopt", "shopt", "set", "alias", "unalias", "autoload", "functions", "unfunction"}, name) {
					opaque = true
				}
			}
		}
		return !opaque
	})
	if opaque {
		return nil, clobbered
	}
	existing := i.shellExpansionValues()
	out := map[string]lineAssignment{}
	for _, a := range trackedOrder {
		call := tracked[a]
		if a.Name == nil {
			continue
		}
		name := a.Name.Value
		if assigned[name] != 1 || poisoned[name] || a.Append || a.Naked || a.Index != nil || a.Array != nil || a.Value == nil || len(out) >= maxLineAssignments {
			continue
		}
		if _, ok := existing[name]; ok {
			continue
		}
		if _, ok := i.Env[name]; ok {
			continue
		}
		value, ok := claudeLiteral(a.Value)
		if !ok || len(value) > maxLineAssignmentValue || !lineAssignmentValue.MatchString(value) {
			continue
		}
		out[name] = lineAssignment{value: value, after: call.End().Offset()}
	}
	for name := range out {
		delete(clobbered, name)
	}
	return out, clobbered
}

const (
	maxLineAssignments     = 32
	maxLineAssignmentValue = 4096
)

// Characters that stay one word through splitting and file-name expansion
// in bash and zsh. A leading = is zsh's command-path expansion.
var lineAssignmentValue = regexp.MustCompile(`^[A-Za-z0-9_./:@%+,-][A-Za-z0-9_./:@%+,=-]*$`)

// valuesAt adds the line's own assignments that have run before offset.
func (i Input) valuesAt(values map[string]string, offset int) map[string]string {
	for name, a := range i.lineAssigned {
		if uint(offset) >= a.after {
			values[name] = a.value
		}
	}
	return values
}

// usesClobbered reports whether word reads a variable the line sets in a way
// the guard does not follow. Such a word is unresolved, even with a default
// like ${R:-x}, because the value at run time is not known.
func (i Input) usesClobbered(word *syntax.Word) bool {
	if len(i.lineClobbered) == 0 {
		return false
	}
	found := false
	syntax.Walk(word, func(node syntax.Node) bool {
		if p, ok := node.(*syntax.ParamExp); ok && p.Param != nil && i.lineClobbered[p.Param.Value] {
			found = true
		}
		return !found
	})
	return found
}
