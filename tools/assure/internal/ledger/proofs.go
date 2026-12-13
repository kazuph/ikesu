package ledger

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const proofImport = "github.com/kazuph/ikesu/internal/assure/proof"

func (s *Scan) scanProofs() error {
	var specFiles []string
	names := make(map[[2]string]bool)
	for _, filename := range slices.Sorted(maps.Keys(s.files)) {
		src := s.files[filename]
		isSpec := strings.HasSuffix(filename, "_spec_test.go")
		if isSpec {
			specFiles = append(specFiles, filename)
		}
		proofAlias, testingAlias := "", ""
		for _, imp := range src.ast.Imports {
			pkg, _ := strconv.Unquote(imp.Path.Value)
			switch pkg {
			case proofImport:
				if proofAlias != "" {
					return fmt.Errorf("%s: multiple imports of the proof package", filename)
				}
				proofAlias = importAlias(imp, "proof")
			case "testing":
				testingAlias = importAlias(imp, "testing")
			}
		}
		if proofAlias == "" || proofAlias == "_" {
			continue
		}
		var invalid error
		ast.PreorderStack(src.ast, nil, func(node ast.Node, ancestors []ast.Node) bool {
			if invalid != nil {
				return false
			}
			literal, ok := node.(*ast.CompositeLit)
			if !ok || !proofLiteral(literal.Type, proofAlias) {
				return true
			}
			test := declaringTest(ancestors, testingAlias)
			if !isSpec || test == "" {
				invalid = fmt.Errorf("%s:%d: proof.Bound must be declared within a Test function in a *_spec_test.go file",
					filename, src.file.PositionFor(literal.Pos(), false).Line)
				return false
			}
			bound, err := parseBound(literal)
			bound.Package, bound.Path, bound.Test = src.pkg, filename, test
			key := [2]string{bound.Package, bound.Name}
			if err == nil && names[key] {
				err = fmt.Errorf("duplicate proof name %q in %s", bound.Name, bound.Package)
			}
			if err != nil {
				if invalid == nil {
					invalid = fmt.Errorf("%s:%d: %w", filename, src.file.Line(literal.Pos()), err)
				}
			} else {
				names[key] = true
				s.Ledger.Checks = append(s.Ledger.Checks, bound)
			}
			return true
		})
		if invalid != nil {
			return invalid
		}
	}
	sortJSON(s.Ledger.Checks)
	return s.specHashes(specFiles)
}

func importAlias(imp *ast.ImportSpec, name string) string {
	if imp.Name != nil {
		return imp.Name.Name
	}
	return name
}

func declaringTest(ancestors []ast.Node, testingAlias string) string {
	if testingAlias == "" || testingAlias == "_" {
		return ""
	}
	for _, node := range ancestors {
		fn, ok := node.(*ast.FuncDecl)
		if !ok {
			continue
		}
		suffix, isTest := strings.CutPrefix(fn.Name.Name, "Test")
		first, _ := utf8.DecodeRuneInString(suffix)
		params := fn.Type.Params.List
		if !isTest || unicode.IsLower(first) || fn.Recv != nil || fn.Type.TypeParams != nil ||
			fn.Type.Results.NumFields() != 0 || len(params) != 1 || len(params[0].Names) > 1 {
			return ""
		}
		pointer, ok := ast.Unparen(params[0].Type).(*ast.StarExpr)
		if !ok {
			return ""
		}
		switch expr := ast.Unparen(pointer.X).(type) {
		case *ast.SelectorExpr:
			if pkg, ok := expr.X.(*ast.Ident); ok && pkg.Name == testingAlias && pkg.Obj == nil && expr.Sel.Name == "T" {
				return fn.Name.Name
			}
		case *ast.Ident:
			if testingAlias == "." && expr.Name == "T" && expr.Obj == nil {
				return fn.Name.Name
			}
		}
		return ""
	}
	return ""
}

func proofLiteral(expr ast.Expr, alias string) bool {
	switch n := expr.(type) {
	case *ast.SelectorExpr:
		ident, ok := n.X.(*ast.Ident)
		return ok && ident.Name == alias && n.Sel.Name == "Bound"
	case *ast.Ident:
		return alias == "." && n.Name == "Bound"
	}
	return false
}

func parseBound(literal *ast.CompositeLit) (Bound, error) {
	bound := Bound{Domain: make(map[string]string), WantPerAction: make(map[string]uint64)}
	seen := make(map[string]bool)
	for _, field := range literal.Elts {
		entry, ok := field.(*ast.KeyValueExpr)
		if !ok {
			return bound, fmt.Errorf("proof.Bound requires keyed constant literals")
		}
		id, ok := entry.Key.(*ast.Ident)
		if !ok || seen[id.Name] {
			return bound, fmt.Errorf("invalid or duplicate proof.Bound field %s", render(entry.Key))
		}
		seen[id.Name] = true
		var err error
		switch id.Name {
		case "Name":
			bound.Name, err = literalString(entry.Value)
		case "Claim":
			bound.Claim, err = literalString(entry.Value)
		case "Depth":
			var depth uint64
			depth, err = literalUint(entry.Value)
			if depth > uint64(^uint(0)>>1) {
				err = fmt.Errorf("depth is outside the int range")
			}
			bound.Depth = int(depth)
		case "WantCases":
			bound.WantCases, err = literalUint(entry.Value)
		case "WantAssumed":
			bound.WantAssumed, err = literalUint(entry.Value)
		case "Domain":
			err = literalMap(entry.Value, bound.Domain, literalString)
		case "WantPerAction":
			err = literalMap(entry.Value, bound.WantPerAction, literalUint)
		default:
			err = fmt.Errorf("unknown field")
		}
		if err != nil {
			return bound, fmt.Errorf("proof.Bound.%s: %w", id.Name, err)
		}
	}
	if bound.Name == "" || bound.Claim == "" || bound.Depth < 1 || len(bound.Domain) == 0 || bound.WantCases <= bound.WantAssumed {
		return bound, fmt.Errorf("proof.Bound requires a name, a claim, positive depth, Domain and valid transitions")
	}
	var total uint64
	for name, count := range bound.WantPerAction {
		if name == "" || count == 0 || count > bound.WantCases-bound.WantAssumed-total {
			return bound, fmt.Errorf("invalid count for action %q", name)
		}
		total += count
	}
	if total != bound.WantCases-bound.WantAssumed {
		return bound, fmt.Errorf("WantPerAction must account for all valid transitions")
	}
	return bound, nil
}

func literalString(expr ast.Expr) (string, error) {
	if lit, ok := expr.(*ast.BasicLit); ok && lit.Kind == token.STRING {
		return strconv.Unquote(lit.Value)
	}
	return "", fmt.Errorf("expected a string literal")
}

func literalUint(expr ast.Expr) (uint64, error) {
	if lit, ok := expr.(*ast.BasicLit); ok && lit.Kind == token.INT {
		return strconv.ParseUint(lit.Value, 0, 64)
	}
	return 0, fmt.Errorf("expected a non-negative integer literal")
}

func literalMap[T any](expr ast.Expr, values map[string]T, parse func(ast.Expr) (T, error)) error {
	lit, ok := expr.(*ast.CompositeLit)
	if !ok {
		return fmt.Errorf("expected a map literal")
	}
	for _, item := range lit.Elts {
		pair, ok := item.(*ast.KeyValueExpr)
		if !ok {
			return fmt.Errorf("expected a map key and value")
		}
		key, err := literalString(pair.Key)
		if err != nil {
			return err
		}
		if _, exists := values[key]; exists {
			return fmt.Errorf("duplicate map key %q", key)
		}
		value, err := parse(pair.Value)
		if err != nil {
			return err
		}
		values[key] = value
	}
	return nil
}

type receipt struct {
	Package     string
	Test        string
	Name        string
	OK          bool
	BoundSHA256 string `json:"bound_sha256"`
	States      uint64
	Transitions uint64
	Assumed     uint64
	PerAction   map[string]uint64 `json:"per_action"`
}

func (s *Scan) VerifyProofs(receipts, tests io.Reader) error {
	events := json.NewDecoder(tests)
	passed := make(map[[2]string]bool)
	for {
		var event struct{ Action, Package, Test string }
		err := events.Decode(&event)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("go test JSON: %w", err)
		}
		if event.Action == "fail" || event.Action == "build-fail" {
			return fmt.Errorf("go test failed: %s %s", event.Package, event.Test)
		}
		if event.Action == "pass" {
			passed[[2]string{event.Package, event.Test}] = true
		}
	}
	bounds := make(map[[2]string]Bound)
	for _, bound := range s.Ledger.Checks {
		bounds[[2]string{bound.Package, bound.Name}] = bound
	}
	decoder := json.NewDecoder(receipts)
	decoder.DisallowUnknownFields()
	for {
		var r receipt
		err := decoder.Decode(&r)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("proof receipt: %w", err)
		}
		key := [2]string{r.Package, r.Name}
		bound, exists := bounds[key]
		if !exists {
			return fmt.Errorf("unknown or duplicate proof receipt: %s %q", r.Package, r.Name)
		}
		digest, err := boundDigest(bound)
		if err != nil {
			return err
		}
		test, _, _ := strings.Cut(r.Test, "/")
		if r.BoundSHA256 != digest || !r.OK || r.States == 0 || r.Test == "" ||
			bound.Test == "" || test != bound.Test ||
			!passed[[2]string{r.Package, r.Test}] || !passed[[2]string{r.Package, ""}] ||
			r.Transitions != bound.WantCases || r.Assumed != bound.WantAssumed || !maps.Equal(r.PerAction, bound.WantPerAction) {
			return fmt.Errorf("proof receipt does not match a passing test and declared bound and counts: %s %q (%+v)", r.Package, r.Name, r)
		}
		delete(bounds, key)
	}
	for _, bound := range s.Ledger.Checks {
		if _, missing := bounds[[2]string{bound.Package, bound.Name}]; missing {
			return fmt.Errorf("missing proof receipt: %s %q", bound.Package, bound.Name)
		}
	}
	for pkg := range s.Ledger.Specs {
		if pkg == leanSpec {
			continue
		}
		if !passed[[2]string{pkg, ""}] {
			return fmt.Errorf("missing package pass event for %s", pkg)
		}
	}
	return nil
}

// Keep this field order in sync with proof.boundDigest in the runtime module.
func boundDigest(bound Bound) (string, error) {
	data, err := json.Marshal([]any{bound.Name, bound.Claim, bound.Depth, bound.Domain,
		bound.WantCases, bound.WantAssumed, bound.WantPerAction})
	if err != nil {
		return "", fmt.Errorf("encode proof bound: %w", err)
	}
	return sha(data), nil
}
