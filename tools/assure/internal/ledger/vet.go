package ledger

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/token"
	"io"
	"maps"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var vetPosition = regexp.MustCompile(`^(.+):([0-9]+):([0-9]+)$`)
var embeddedPosition = regexp.MustCompile(`[^\s"\x60()]+\.go:[0-9]+(?::[0-9]+)?`)
var variableLine = regexp.MustCompile(`(?i)\b(?:at |on )?lines? [0-9]+\b`)

type diagnostic struct {
	Posn    string
	Message string
}

func (s *Scan) AddVet(target string, input io.Reader) error {
	if !slices.Contains(Targets, target) {
		return fmt.Errorf("unexpected vet target %q", target)
	}
	if _, exists := s.Ledger.Ratchet[target]; exists {
		return fmt.Errorf("duplicate vet target %s", target)
	}
	dec := json.NewDecoder(input)
	findings := make(map[string]Finding)
	typed := make(map[[2]string]Entry)
	coverage := make(map[string][]string)
	complete := false
	objects := 0
	for {
		var tree map[string]map[string]json.RawMessage
		if err := dec.Decode(&tree); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return fmt.Errorf("%s vet JSON: %w", target, err)
		}
		if tree == nil {
			return fmt.Errorf("%s vet JSON: expected a package object", target)
		}
		if complete {
			return fmt.Errorf("%s vet JSON: data after completion marker", target)
		}
		if footer, exists := tree["@assure-complete"]; exists {
			if len(tree) != 1 || footer == nil || len(footer) != 0 {
				return fmt.Errorf("%s vet JSON: invalid completion marker", target)
			}
			complete = true
			continue
		}
		objects++
		for _, pkg := range slices.Sorted(maps.Keys(tree)) {
			analyzers := tree[pkg]
			if analyzers == nil || pkg == "" {
				return fmt.Errorf("%s vet JSON: invalid package %q", target, pkg)
			}
			if _, exists := coverage[pkg]; exists {
				return fmt.Errorf("%s vet JSON: duplicate package %s", target, pkg)
			}
			for _, analyzer := range slices.Sorted(maps.Keys(analyzers)) {
				raw := bytes.TrimSpace(analyzers[analyzer])
				if len(raw) == 0 || raw[0] != '[' {
					return fmt.Errorf("%s %s %s: analyzer error or invalid result: %s", target, pkg, analyzer, raw)
				}
				var diagnostics []diagnostic
				if err := json.Unmarshal(raw, &diagnostics); err != nil {
					return fmt.Errorf("%s %s %s: %w", target, pkg, analyzer, err)
				}
				if analyzer == "coverageaudit" {
					files, err := s.coveredFiles(diagnostics)
					if err != nil {
						return fmt.Errorf("%s %s: %w", target, pkg, err)
					}
					coverage[pkg] = files
					continue
				}
				for _, d := range diagnostics {
					if err := s.addDiagnostic(target, pkg, analyzer, d, findings, typed); err != nil {
						return err
					}
				}
			}
			if _, exists := coverage[pkg]; !exists {
				return fmt.Errorf("%s vet JSON: missing file coverage for %s", target, pkg)
			}
		}
	}
	if objects == 0 {
		return fmt.Errorf("%s vet JSON: empty input", target)
	}
	if !complete || len(coverage) == 0 {
		return fmt.Errorf("%s vet JSON: missing completion marker or analyzed packages", target)
	}
	if s.Ledger.VetCoverage == nil {
		s.Ledger.VetCoverage = make(map[string]map[string][]string)
	}
	s.Ledger.VetCoverage[target] = coverage
	s.Ledger.Ratchet[target] = make([]Finding, 0, len(findings))
	for _, finding := range findings {
		s.Ledger.Ratchet[target] = append(s.Ledger.Ratchet[target], finding)
	}
	sortJSON(s.Ledger.Ratchet[target])
	s.Ledger.DiscardedErrors[target] = make([]Entry, 0, len(typed))
	for _, entry := range typed {
		s.Ledger.DiscardedErrors[target] = append(s.Ledger.DiscardedErrors[target], entry)
	}
	sortJSON(s.Ledger.DiscardedErrors[target])
	return nil
}

func (s *Scan) coveredFiles(diagnostics []diagnostic) ([]string, error) {
	if len(diagnostics) == 0 {
		return nil, fmt.Errorf("empty analyzed file list")
	}
	files := make([]string, 0, len(diagnostics))
	for _, d := range diagnostics {
		if d.Message == "" {
			return nil, fmt.Errorf("missing physical filename")
		}
		name, err := pathWithin(s.root, d.Message)
		if err != nil {
			return nil, err
		}
		if s.files[name] == nil {
			return nil, fmt.Errorf("analyzed file is absent from indexed source: %s", name)
		}
		files = append(files, name)
	}
	slices.Sort(files)
	return slices.Compact(files), nil
}

func (s *Scan) addDiagnostic(target, pkg, analyzer string, d diagnostic, findings map[string]Finding, typed map[[2]string]Entry) error {
	if d.Posn == "" || d.Message == "" {
		return fmt.Errorf("%s %s %s: diagnostic is missing a position or message", target, pkg, analyzer)
	}
	switch analyzer {
	case "unsafeaudit", "panicaudit":
		return fmt.Errorf("%s %s %s: %s: %s", target, pkg, analyzer, d.Posn, d.Message)
	case "nilaway", "checklocks", "discardaudit":
		// Inventory findings below.
	default:
		return fmt.Errorf("%s %s: unexpected analyzer %q", target, pkg, analyzer)
	}
	decl := "(package)"
	if analyzer == "checklocks" && d.Posn == "-" {
		// Some lock-state diagnostics have token.NoPos and apply to the package.
	} else {
		src, pos, err := s.diagnosticSource(d.Posn, d.Message, analyzer == "nilaway")
		if err != nil {
			return err
		}
		decl = src.declarationAt(pos)
		if analyzer == "discardaudit" {
			entry, ok := src.discards[pos]
			if !ok {
				return fmt.Errorf("%s: typed discard is absent from the syntax inventory", d.Posn)
			}
			// An ordinary file can occur in both the package and its test variant.
			typed[[2]string{entry.Path, strconv.Itoa(int(pos))}] = entry
			return nil
		}
	}
	msg := embeddedPosition.ReplaceAllString(d.Message, "<位置>")
	msg = strings.Join(strings.Fields(variableLine.ReplaceAllString(msg, "<行>")), " ")
	fingerprint, err := json.Marshal([4]string{analyzer, pkg, decl, msg})
	if err != nil {
		return err
	}
	id := sha(fingerprint)[:16]
	finding := findings[id]
	if finding.Count == 0 {
		finding = Finding{analyzer, pkg, decl, id, msg, 0}
	} else if finding.Analyzer != analyzer || finding.Package != pkg || finding.Function != decl || finding.Message != msg {
		return fmt.Errorf("ratchet fingerprint collision: %s", id)
	}
	finding.Count++
	findings[id] = finding
	return nil
}

func (s *Scan) diagnosticSource(position, message string, nilaway bool) (*source, token.Pos, error) {
	match := vetPosition.FindStringSubmatch(position)
	if match == nil {
		return nil, 0, fmt.Errorf("invalid vet source position %q", position)
	}
	name, err := pathWithin(s.root, match[1])
	if err != nil {
		return nil, 0, err
	}
	src := s.files[name]
	if src == nil && nilaway && !filepath.IsAbs(match[1]) && path.Base(name) == name {
		// Imported facts sometimes retain only the basename. NilAway's flow
		// message carries the package-relative path for that same source line.
		src = s.nilawaySource(name, match[2], message)
	}
	line, lineErr := strconv.Atoi(match[2])
	column, columnErr := strconv.Atoi(match[3])
	if src == nil || lineErr != nil || columnErr != nil || line < 1 || line > src.file.LineCount() || column < 1 {
		return nil, 0, fmt.Errorf("vet position is not in indexed source: %s", position)
	}
	start := src.file.LineStart(line)
	end := token.Pos(src.file.Base() + src.file.Size())
	if line < src.file.LineCount() {
		end = src.file.LineStart(line+1) - 1
	}
	if column-1 > int(end-start) {
		return nil, 0, fmt.Errorf("vet column is outside the source line: %s", position)
	}
	return src, start + token.Pos(column-1), nil
}

func (s *Scan) nilawaySource(basename, line, message string) *source {
	var result *source
	for _, location := range embeddedPosition.FindAllString(message, -1) {
		index := strings.Index(location, ".go:")
		filename := location[:index+3]
		lineNumber, _, _ := strings.Cut(location[index+4:], ":")
		if path.Base(filename) != basename || lineNumber != line {
			continue
		}
		for name, candidate := range s.files {
			if filename == name || strings.HasSuffix(name, "/"+filename) {
				if result != nil && result != candidate {
					return nil
				}
				result = candidate
			}
		}
	}
	return result
}
