package ledger

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"regexp"
	"slices"
	"strings"
)

const leanRoot = "docs/formal/lean/"
const leanSpec = "lean:layout"
const leanNamespace = "IkesuLayout."
const leanSpecFile = leanRoot + "IkesuLayout/Spec.lean"

var leanConfig = []string{
	leanRoot + "lean-toolchain", leanRoot + "lake-manifest.json", leanRoot + "lakefile.toml",
}

type leanClaim struct {
	theorem, statement, module string
}

var leanClaims = []leanClaim{
	{"admissible_step_exists", "AdmissibleStepExists", "Operations"},
	{"focused_unique", "FocusedUnique", "Geometry"},
	{"new_wf", "NewWF", "Tree"},
	{"panes_ids", "PanesIds", "Geometry"},
	{"panes_inside", "PanesInside", "Geometry"},
	{"panes_tile", "PanesTile", "Geometry"},
	{"ratio_only_keeps_leaves", "RatioOnlyKeepsLeaves", "Functional"},
	{"restore_wf", "RestoreWF", "Tree"},
	{"rotate_inverse", "RotateInverse", "Functional"},
	{"rotate_leaves", "RotateLeaves", "Functional"},
	{"run_wf", "RunWF", "Operations"},
	{"step_wf", "StepWF", "Operations"},
	{"swap_involution", "SwapInvolution", "Functional"},
	{"tileBool_iff", "TileBoolIff", "TileCheck"},
	{"wfBool_iff", "WfBoolIff", "Tree"},
}

// Match raw text, including comments and strings. Imports outside the
// auditor must use a single, canonical import line from the allowlist.
// Execution and extension forms follow Lean 4.29.1's Init/Tactics,
// Init/Notation, Init/Simproc, Init/Grind/Propagator and Lean/Parser.
var forbiddenLean = regexp.MustCompile(`\b(?:` +
	`sorry|admit|axiom|native_decide|bv_decide|implemented_by|extern|unsafe|partial|opaque|csimp|` +
	`run_cmd|run_elab|run_meta|run_tac|by_elab|include_str|eval_prec|eval_prio|` +
	`macro|macro_rules|syntax|declare_syntax_cat|notation|infix|infixl|infixr|prefix|postfix|binder_predicate|` +
	`elab|elab_rules|register_parser_alias|register_tactic_tag|tactic_extension|attribute|docs_to_verso|` +
	`(?:builtin_)?(?:d?simproc(?:_decl|_pattern)?|grind_propagator)|` +
	`set_option|register_option|register_builtin_option|initialize|builtin_initialize|init|builtin_init)\b|` +
	`#[\s]*[\pL_][\pL\pN_]*`)
var leanAnnotation = regexp.MustCompile(`@\s*\[`)
var allowedLeanAnnotation = regexp.MustCompile(`^@\s*\[\s*simp\s*\]`)
var leanImport = regexp.MustCompile(`\bimport\b`)
var allowedLeanImport = regexp.MustCompile(`^[ \t]*import[ \t]+(Init|IkesuLayout(\.[A-Za-z_][A-Za-z0-9_]*)+)[ \t]*\r?$`)

func leanInputs(fsys fs.FS) ([]string, error) {
	dir := strings.TrimSuffix(leanRoot, "/")
	info, err := fs.Lstat(fsys, dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("Lean project is not a regular directory: %s", dir)
	}
	files := slices.Clone(leanConfig)
	for _, name := range append(slices.Clone(files), leanRoot+"IkesuLayout.lean", leanRoot+"Audit.lean", leanRoot+"Oracle.lean") {
		info, err := fs.Lstat(fsys, name)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("non-regular Lean input: %s", name)
		}
	}
	err = fs.WalkDir(fsys, dir, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && name == leanRoot+".lake" {
			return fs.SkipDir
		}
		if entry.IsDir() || !strings.HasSuffix(name, ".lean") {
			return nil
		}
		if !entry.Type().IsRegular() || strings.ContainsAny(name, "\r\n") {
			return fmt.Errorf("invalid Lean source: %q", name)
		}
		files = append(files, name)
		return nil
	})
	return files, err
}

// LeanSourceInventory checks all Lean sources and hashes the inputs used by
// Lake and the registry. Audit.lean is trusted to run compiler commands.
func LeanSourceInventory(fsys fs.FS) (Digest, error) {
	files, err := leanInputs(fsys)
	if err != nil {
		return Digest{}, err
	}
	for _, name := range files {
		if !strings.HasSuffix(name, ".lean") || name == leanRoot+"Audit.lean" {
			continue
		}
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return Digest{}, err
		}
		if bad := forbiddenLean.FindIndex(data); bad != nil {
			line := strings.Count(string(data[:bad[0]]), "\n") + 1
			return Digest{}, fmt.Errorf("%s:%d: forbidden Lean source text %q", name, line, data[bad[0]:bad[1]])
		}
		// Registration attributes can install tactics, elaborators, macros or
		// parser hooks. Proofs currently use only the standard simp attribute.
		for _, loc := range leanAnnotation.FindAllIndex(data, -1) {
			if !allowedLeanAnnotation.Match(data[loc[0]:]) {
				line := strings.Count(string(data[:loc[0]]), "\n") + 1
				return Digest{}, fmt.Errorf("%s:%d: Lean annotation is outside the allowlist", name, line)
			}
		}
		for i, line := range strings.Split(string(data), "\n") {
			if leanImport.MatchString(line) && !allowedLeanImport.MatchString(line) {
				return Digest{}, fmt.Errorf("%s:%d: Lean import is outside the allowlist", name, i+1)
			}
		}
	}
	return hashFiles(fsys, files)
}

// The separately displayed count comes from the same declared bound used
// for the mandatory Go proof receipt.
func (s *Scan) scanLeanDifferential() error {
	for _, b := range s.Ledger.Checks {
		if b.Path == "internal/layout/lean_diff_spec_test.go" &&
			b.Test == "TestLeanLayoutDifferential" && b.Name == "lean-layout-operations" {
			s.Ledger.LeanDifferentialTransitions = b.WantCases
			return nil
		}
	}
	return errors.New("missing bounded check owned by TestLeanLayoutDifferential")
}

func (s *Scan) scanLean() error {
	if _, err := fs.Stat(s.fsys, strings.TrimSuffix(leanRoot, "/")); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil // The base ledger can predate the Lean project.
		}
		return err
	}
	digest, err := LeanSourceInventory(s.fsys)
	if err != nil {
		return err
	}
	s.Ledger.Specs[leanSpec] = digest
	spec, err := fs.ReadFile(s.fsys, leanSpecFile)
	if err != nil {
		return err
	}
	toolchain, err := fs.ReadFile(s.fsys, leanRoot+"lean-toolchain")
	if err != nil {
		return err
	}
	for _, claim := range leanClaims {
		// Hash the exact source of the named proposition, including indented
		// continuation lines. The full spec/model digest covers its dependencies.
		pattern := regexp.MustCompile(`(?m)^def ` + claim.statement + ` : Prop := [^\n]*(?:\n[ \t]+[^\n]+)*`)
		statements := pattern.FindAll(spec, -1)
		if len(statements) != 1 {
			return fmt.Errorf("%s: expected one declaration for %s", leanSpecFile, claim.statement)
		}
		proof, err := fs.ReadFile(s.fsys, leanRoot+"IkesuLayout/Proofs/"+claim.module+".lean")
		if err != nil {
			return err
		}
		s.Ledger.Lean = append(s.Ledger.Lean, LeanProof{
			Theorem: leanNamespace + claim.theorem, Axioms: []string{}, Toolchain: strings.TrimSpace(string(toolchain)),
			FileSHA256: sha(proof), StatementSHA256: sha(statements[0]),
		})
	}
	return s.scanLeanDifferential()
}

func allowedLeanAxioms(axioms []string) bool {
	for _, a := range axioms {
		switch a {
		case "propext", "Classical.choice", "Quot.sound":
		default:
			return false
		}
	}
	return slices.IsSorted(axioms) && len(slices.Compact(slices.Clone(axioms))) == len(axioms)
}

// AddLeanAudit binds the list emitted by Audit.lean to the independently
// hashed source. Every main theorem must have exactly one audit record.
func (s *Scan) AddLeanAudit(receipt io.Reader) error {
	expected := make(map[string]string, len(leanClaims))
	for _, claim := range leanClaims {
		expected[leanNamespace+claim.theorem] = leanNamespace + "Spec." + claim.statement
	}
	records := make(map[string][]string)
	scanner := bufio.NewScanner(receipt)
	source := s.Ledger.Specs[leanSpec].SHA256
	if source == "" || !scanner.Scan() || scanner.Text() != "source-sha256\t"+source {
		return fmt.Errorf("Lean audit: missing or mismatched source digest")
	}
	for scanner.Scan() {
		fields := strings.Split(scanner.Text(), "\t")
		if len(fields) != 3 || expected[fields[0]] == "" || expected[fields[0]] != fields[1] {
			return fmt.Errorf("unexpected Lean audit record: %q", scanner.Text())
		}
		if _, duplicate := records[fields[0]]; duplicate {
			return fmt.Errorf("duplicate Lean audit record: %s", fields[0])
		}
		axioms := []string{}
		if fields[2] != "" {
			axioms = strings.Split(fields[2], ",")
		}
		if !allowedLeanAxioms(axioms) {
			return fmt.Errorf("unexpected Lean axioms for %s: %v", fields[0], axioms)
		}
		records[fields[0]] = axioms
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if len(records) != len(s.Ledger.Lean) {
		return fmt.Errorf("Lean audit: got %d records for %d theorems", len(records), len(s.Ledger.Lean))
	}
	for i, proof := range s.Ledger.Lean {
		axioms, ok := records[proof.Theorem]
		if !ok {
			return fmt.Errorf("missing Lean audit record: %s", proof.Theorem)
		}
		s.Ledger.Lean[i].Axioms = axioms
	}
	return nil
}

// The base audit deliberately does not execute any proposed Lean code. It
// checks the recorded declaration against its own source hashes. The assure
// job independently checks the recorded axiom lists against the kernel.
//
// Every theorem this auditor knows must be declared with the hashes it
// regenerated. A declared theorem it does not know (one a later PR added to
// the claim list) cannot be checked here: it is kept as declared, and Compare
// lists it as an addition, so it merges only with the owner's approval. The
// assure job checks every declared theorem against the Lean kernel with the
// head's own claim list.
func (s *Scan) AddDeclaredLean(declarations []LeanProof) error {
	byName := make(map[string]LeanProof, len(declarations))
	for _, declared := range declarations {
		if _, duplicate := byName[declared.Theorem]; duplicate {
			return fmt.Errorf("duplicate Lean declaration: %s", declared.Theorem)
		}
		if !strings.HasPrefix(declared.Theorem, leanNamespace) || declared.Axioms == nil || !allowedLeanAxioms(declared.Axioms) {
			return fmt.Errorf("invalid Lean declaration: %q", declared.Theorem)
		}
		byName[declared.Theorem] = declared
	}
	known := make(map[string]bool, len(s.Ledger.Lean))
	for i, actual := range s.Ledger.Lean {
		declared, ok := byName[actual.Theorem]
		if !ok || declared.Toolchain != actual.Toolchain ||
			declared.FileSHA256 != actual.FileSHA256 || declared.StatementSHA256 != actual.StatementSHA256 {
			return fmt.Errorf("Lean declarations do not match source inventory at %s", actual.Theorem)
		}
		s.Ledger.Lean[i].Axioms = declared.Axioms
		known[actual.Theorem] = true
	}
	for _, declared := range declarations {
		if known[declared.Theorem] {
			continue
		}
		if len(s.Ledger.Lean) > 0 && declared.Toolchain != s.Ledger.Lean[0].Toolchain {
			return fmt.Errorf("Lean declaration %s uses another toolchain", declared.Theorem)
		}
		s.Ledger.Lean = append(s.Ledger.Lean, declared)
	}
	return nil
}
