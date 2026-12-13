// Package ledger inventories the source-level exceptions and review boundaries
// of the assure checks.
package ledger

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

const Schema = 2
const Promise = "TCB と仮定が正しく、CI の assure ジョブが緑なら、対象の検査が通り、宣言された上限と実行件数が一致し、信頼台帳が入力と一致する。ASSUMPTIONS.md に挙げる保証外の性質は主張しない。"
const Scope = "本番コードへの有界全数検査の適用は PR1 時点で 0 件（PR2 から）。配布4構成のうち linux/arm64 と darwin/amd64 は vet 未検査。"

var Targets = []string{"linux/amd64", "darwin/arm64"}

type Entry struct {
	Kind    string `json:"kind"`
	Path    string `json:"path"`
	Decl    string `json:"decl"`
	Ordinal int    `json:"ordinal"`
	Text    string `json:"text"`
}

type Lock struct {
	Path    string `json:"path"`
	Package string `json:"package"`
	Type    string `json:"type"`
	Field   string `json:"field"`
	Kind    string `json:"kind"`
	Lock    string `json:"lock"`
}

type Finding struct {
	Analyzer    string `json:"analyzer"`
	Package     string `json:"package"`
	Function    string `json:"function"`
	Fingerprint string `json:"fingerprint"`
	Message     string `json:"message"`
	Count       int    `json:"count"`
}

type Bound struct {
	Package       string            `json:"package"`
	Path          string            `json:"path"`
	Test          string            `json:"test"`
	Name          string            `json:"name"`
	Claim         string            `json:"claim"`
	Depth         int               `json:"depth"`
	Domain        map[string]string `json:"domain"`
	WantCases     uint64            `json:"want_cases"`
	WantAssumed   uint64            `json:"want_assumed"`
	WantPerAction map[string]uint64 `json:"want_per_action"`
}

type Digest struct {
	SHA256 string   `json:"sha256"`
	Files  []string `json:"files"`
}

type TCB struct {
	Go         string            `json:"go"`
	ToolInputs Digest            `json:"tool_inputs"`
	FileHashes map[string]string `json:"file_hashes"`
	Gates      map[string]string `json:"gates"`
}

// LeanProof identifies an audited theorem and fingerprints its proof and proposition.
type LeanProof struct {
	Theorem         string   `json:"theorem"`
	Axioms          []string `json:"axioms"`
	Toolchain       string   `json:"toolchain"`
	FileSHA256      string   `json:"file_sha256"`
	StatementSHA256 string   `json:"statement_sha256"`
}

type Ledger struct {
	Schema                      int                            `json:"schema"`
	Promise                     string                         `json:"promise"`
	Scope                       string                         `json:"scope"`
	TCB                         TCB                            `json:"tcb"`
	EscapeHatches               []Entry                        `json:"escape_hatches"`
	Checklocks                  []Lock                         `json:"checklocks"`
	DiscardedErrors             map[string][]Entry             `json:"discarded_errors"`
	Ratchet                     map[string][]Finding           `json:"ratchet"`
	VetCoverage                 map[string]map[string][]string `json:"vet_coverage"`
	Checks                      []Bound                        `json:"checks"`
	LeanDifferentialTransitions uint64                         `json:"lean_differential_transitions,omitempty"`
	Lean                        []LeanProof                    `json:"lean"`
	Specs                       map[string]Digest              `json:"specs"`
	Assumptions                 string                         `json:"assumptions"`
}

type Scan struct {
	Ledger Ledger
	files  map[string]*source
	fsys   fs.FS
	root   string
	module string
}

func packagePath(module, filename string) string {
	if dir := path.Dir(filename); dir != "." {
		return module + "/" + dir
	}
	return module
}

func (s *Scan) PackageDirectories() []string {
	var dirs []string
	for pkg := range s.Ledger.Specs {
		if pkg == leanSpec {
			continue
		}
		dirs = append(dirs, "./"+strings.TrimPrefix(pkg, s.module+"/"))
	}
	slices.Sort(dirs)
	return dirs
}

func (s *Scan) JSON() ([]byte, error) {
	content, err := json.MarshalIndent(s.Ledger, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(content, '\n'), nil
}

func sha(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func pathWithin(root, name string) (string, error) {
	if !filepath.IsAbs(name) {
		name = filepath.Join(root, name)
	}
	relative, err := filepath.Rel(root, name)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("diagnostic path outside repository: %q", name)
	}
	return filepath.ToSlash(relative), nil
}

func sortJSON[T any](list []T) {
	slices.SortFunc(list, func(a, b T) int {
		left, _ := json.Marshal(a)
		right, _ := json.Marshal(b)
		return strings.Compare(string(left), string(right))
	})
}
