package guard

import (
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// lineAssignment is a shell variable set by a plain top-level assignment of
// the line, such as R=/path in "R=/path; git -C $R push". Commands after it
// in the same line expand $R to the value, like the shell does.
type lineAssignment struct {
	value string
	after uint // the assignment ends here; only later commands see it
}

// lineAssignments collects variables the shell is sure to have set when a
// later command of the line runs. Only a whole top-level statement, or the
// first command of a top-level && / || chain, counts: both always run and
// run in the current shell. A variable is left out when the line could set
// it anywhere else (another assignment, a loop, read, arithmetic, ${X:=}) or
// when the line can run code the guard cannot see (eval, source, functions,
// traps). Values must be literal after expanding what is already known.
func lineAssignments(i Input, tree *syntax.File) map[string]lineAssignment {
	if i.runtimeLine || i.scriptBody {
		return nil
	}
	tracked := map[*syntax.Assign]bool{}
	var order []*syntax.CallExpr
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
		order = append(order, call)
		for _, a := range call.Assigns {
			tracked[a] = true
		}
	}
	if len(order) == 0 {
		return nil
	}
	poisoned := map[string]bool{}
	opaque := false
	syntax.Walk(tree, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.Assign:
			if n.Name != nil && !tracked[n] {
				poisoned[n.Name.Value] = true
			}
		case *syntax.ForClause:
			if it, ok := n.Loop.(*syntax.WordIter); ok && it.Name != nil {
				poisoned[it.Name.Value] = true
			} else {
				opaque = true // C-style loops assign in arithmetic
			}
		case *syntax.ArithmExp, *syntax.ArithmCmd, *syntax.LetClause:
			opaque = true
		case *syntax.ParamExp:
			if n.Exp != nil && (n.Exp.Op == syntax.AssignUnset || n.Exp.Op == syntax.AssignUnsetOrNull) && n.Param != nil {
				poisoned[n.Param.Value] = true
			}
		case *syntax.FuncDecl, *syntax.DeclClause:
			opaque = true
		case *syntax.CallExpr:
			if len(n.Args) > 0 {
				if name, ok := claudeLiteral(n.Args[0]); !ok || has([]string{"eval", "source", ".", "read", "readarray", "mapfile", "getopts", "printf", "unset", "trap", "typeset", "declare", "local", "export", "readonly", "let", "builtin", "command", "exec", "vared", "zparseopts", "select"}, name) {
					if ok && name == "printf" {
						for _, w := range n.Args[1:] {
							if v, ok := claudeLiteral(w); ok && v == "-v" {
								opaque = true
							}
						}
					} else {
						opaque = true
					}
				}
			}
		}
		return !opaque
	})
	if opaque {
		return nil
	}
	values := i.shellExpansionValues()
	cfg := &expand.Config{NoUnset: true}
	out := map[string]lineAssignment{}
	for _, call := range order {
		for _, a := range call.Assigns {
			name := ""
			if a.Name != nil {
				name = a.Name.Value
			}
			if name == "" || a.Append || a.Naked || a.Index != nil || a.Array != nil || a.Value == nil || poisoned[name] {
				poisoned[name] = true
				delete(out, name)
				continue
			}
			cfg.Env = expand.ListEnviron(environment(values)...)
			value, err := i.runtimeLiteral(cfg, a.Value)
			if err != nil {
				poisoned[name] = true
				delete(out, name)
				continue
			}
			values[name] = value
			out[name] = lineAssignment{value: value, after: call.End().Offset()}
		}
	}
	for name := range poisoned {
		delete(out, name)
	}
	return out
}

// valuesAt adds the line's own assignments that have run before offset.
func (i Input) valuesAt(values map[string]string, offset int) map[string]string {
	for name, a := range i.lineAssigned {
		if uint(offset) >= a.after {
			values[name] = a.value
		}
	}
	return values
}
