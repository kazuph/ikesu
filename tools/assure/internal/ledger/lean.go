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
const leanModelFile = leanRoot + "IkesuLayout/Model.lean"

var leanTCB = []string{
	leanRoot + "lean-toolchain", leanRoot + "lake-manifest.json", leanRoot + "lakefile.toml",
	leanRoot + "Audit.lean", leanRoot + "Oracle.lean", leanRoot + "IkesuLayout/Float.lean",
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
	{"restore_wf", "RestoreWF", "Tree"},
	{"run_wf", "RunWF", "Operations"},
	{"step_wf", "StepWF", "Operations"},
	{"tileBool_iff", "TileBoolIff", "TileCheck"},
	{"wfBool_iff", "WfBoolIff", "Tree"},
}

// This is deliberately a source-text check, including comments. The kernel
// audit independently verifies the declared theorem types and their axioms.
var forbiddenLean = regexp.MustCompile(`(?s)\b(sorry|admit|axiom|native_decide|bv_decide|implemented_by|extern|unsafe|partial|opaque|csimp|macro|syntax|notation|elab|set_option)\b|\bimport(?:[[:space:]]+|/-.*?-/|--[^\n]*\n)+Lean\b`)

func CheckLeanSources(fsys fs.FS) error {
	check := func(name string) error {
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		if bad := forbiddenLean.FindIndex(data); bad != nil {
			line := strings.Count(string(data[:bad[0]]), "\n") + 1
			return fmt.Errorf("%s:%d: forbidden Lean source text %q", name, line, data[bad[0]:bad[1]])
		}
		return nil
	}
	for _, name := range []string{leanRoot + "Oracle.lean", leanRoot + "IkesuLayout.lean"} {
		if err := check(name); err != nil {
			return err
		}
	}
	return fs.WalkDir(fsys, leanRoot+"IkesuLayout", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(name, ".lean") {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("non-regular Lean source: %s", name)
		}
		return check(name)
	})
}

func (s *Scan) scanLean() error {
	if _, err := fs.Stat(s.fsys, strings.TrimSuffix(leanRoot, "/")); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil // The base ledger can predate the Lean project.
		}
		return err
	}
	if err := CheckLeanSources(s.fsys); err != nil {
		return err
	}
	digest, err := hashFiles(s.fsys, []string{leanSpecFile, leanModelFile})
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
	return nil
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
func (s *Scan) AddDeclaredLean(declarations []LeanProof) error {
	if len(declarations) != len(s.Ledger.Lean) {
		return fmt.Errorf("Lean declaration count differs from source inventory")
	}
	for i, actual := range s.Ledger.Lean {
		declared := declarations[i]
		if declared.Theorem != actual.Theorem || declared.Toolchain != actual.Toolchain ||
			declared.FileSHA256 != actual.FileSHA256 || declared.StatementSHA256 != actual.StatementSHA256 ||
			declared.Axioms == nil || !allowedLeanAxioms(declared.Axioms) {
			return fmt.Errorf("Lean declarations do not match source inventory at %s", actual.Theorem)
		}
		s.Ledger.Lean[i].Axioms = declared.Axioms
	}
	return nil
}
