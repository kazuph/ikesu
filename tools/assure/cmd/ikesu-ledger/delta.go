package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strings"

	"github.com/kazuph/ikesu/tools/assure/internal/coverage"
	"github.com/kazuph/ikesu/tools/assure/internal/ledger"
)

func git(root string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	raw, err := cmd.Output()
	var status *exec.ExitError
	if errors.As(err, &status) {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, status.Stderr)
	}
	return raw, err
}

func commit(root, ref string) (string, error) {
	if ref == "" {
		return "", errors.New("a base Git ref is required")
	}
	raw, err := git(root, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	return strings.TrimSpace(string(raw)), err
}

func changedTrustedPaths(opts options, root *os.Root) ([]string, error) {
	base, err := commit(opts.root, opts.base)
	if err != nil {
		return nil, err
	}
	head, err := commit(opts.root, opts.head)
	if err != nil {
		return nil, err
	}
	trusted, err := ledger.TrustedPaths(root.FS())
	if err != nil {
		return nil, err
	}
	// Git detects both additions and deletions, including a removed old
	// replacement path via the go.mod change. Disable renames to see both names.
	data, err := git(opts.root, "diff", "--name-only", "-z", "--no-renames", base+"..."+head, "--")
	if err != nil {
		return nil, err
	}
	var changed []string
	for _, name := range strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00") {
		if strings.HasSuffix(name, "_spec_test.go") {
			changed = append(changed, name)
			continue
		}
		for _, path := range trusted {
			if name == path || strings.HasSuffix(path, "/") && strings.HasPrefix(name, path) {
				changed = append(changed, name)
				break
			}
		}
	}
	return changed, nil
}

func delta(opts options, root *os.Root) error {
	base, err := commit(opts.root, opts.base)
	if err != nil {
		return err
	}
	tools, err := git(opts.root, "ls-tree", base, "--", "tools/assure")
	if err != nil {
		return err
	}
	if len(tools) == 0 {
		history, err := git(opts.root, "log", "--full-history", "--format=%H", "-1", base, "--", "tools/assure")
		if err != nil {
			return err
		}
		if len(history) != 0 {
			return errors.New("base is missing tools/assure after previously introducing it")
		}
		return writeSummary(os.Stdout, "bootstrap: base has no assure history\n")
	}
	before, err := git(opts.root, "show", base+":"+ledgerPath)
	if err != nil {
		return err
	}
	current, err := root.ReadFile(ledgerPath)
	if err != nil {
		return err
	}
	var previous, next ledger.Ledger
	if err := json.Unmarshal(before, &previous); err != nil {
		return fmt.Errorf("base trust ledger: %w", err)
	}
	if previous.Schema != ledger.Schema {
		return fmt.Errorf("base trust ledger: unexpected schema %d", previous.Schema)
	}
	if len(opts.vet) > 0 {
		scan, err := inventory(opts, root)
		if err != nil {
			return err
		}
		// Read the declared schema and the Lean receipt metadata without
		// executing the PR's Lean sources. Source hashes and analyzer
		// evidence are independently regenerated.
		var declared struct {
			Schema int
			Lean   []ledger.LeanProof
		}
		if err := json.Unmarshal(current, &declared); err != nil {
			return fmt.Errorf("head trust ledger: %w", err)
		}
		if err := scan.AddDeclaredLean(declared.Lean); err != nil {
			return err
		}
		next = scan.Ledger
		next.Schema = declared.Schema
	} else {
		if err := json.Unmarshal(current, &next); err != nil {
			return fmt.Errorf("head trust ledger: %w", err)
		}
	}
	paths, err := changedTrustedPaths(opts, root)
	if err != nil {
		return err
	}
	present := func(name string) bool {
		_, err := root.Lstat(name)
		return err == nil
	}
	changes := ledger.Compare(previous, next, paths, present)
	regressions, err := coverageRegressions(opts, base, root)
	if err != nil {
		return err
	}
	changes.Weakening = append(changes.Weakening, regressions...)
	config, err := configWeakening(opts.root, base, root)
	if err != nil {
		return err
	}
	changes.Weakening = append(changes.Weakening, config...)
	leanWeak, leanRecorded, err := ledger.LeanSpecChanges(func(name string) ([]byte, error) {
		return baseFile(opts.root, base, name)
	}, root.ReadFile)
	if err != nil {
		return err
	}
	changes.Weakening = append(changes.Weakening, leanWeak...)
	changes.Recorded = append(changes.Recorded, leanRecorded...)
	if err := writeSummary(os.Stdout, changes.Summary()); err != nil {
		return err
	}
	if len(changes.Weakening) > 0 {
		return fmt.Errorf("検証を弱める変更が %d 件ある（CI だけで判定し、承認で通す道はない）", len(changes.Weakening))
	}
	return nil
}

// coverageRegressions compares docs/formal/COVERAGE.json between the base and
// the audited tree and checks the audited ledger against the audited tree.
// A removed entry, a weaker class, dropped evidence, properties or CI run
// configurations, a covered package moved to the exclusions, and evidence
// or entry points the ledger names that no longer exist all weaken what is
// verified, so each one fails the audit. The static check reads the tree
// only; it runs no code of the PR.
func coverageRegressions(opts options, base string, root *os.Root) ([]string, error) {
	listed, err := git(opts.root, "ls-tree", base, "--", coverage.Path)
	if err != nil {
		return nil, err
	}
	if len(listed) == 0 {
		return nil, nil // the base predates the coverage ledger
	}
	before, err := git(opts.root, "show", base+":"+coverage.Path)
	if err != nil {
		return nil, err
	}
	previous, err := coverage.Parse(before)
	if err != nil {
		return nil, fmt.Errorf("base %w", err)
	}
	if _, err := root.Stat(coverage.Path); errors.Is(err, fs.ErrNotExist) {
		return []string{"検証区分の削除: " + coverage.Path}, nil // a deleted ledger is itself the regression
	}
	current, err := root.ReadFile(coverage.Path)
	if err != nil {
		return nil, err
	}
	next, err := coverage.Parse(current)
	if err != nil {
		return nil, fmt.Errorf("head %w", err)
	}
	regressions := coverage.Regressions(previous, next)
	if err := coverage.Check(next, coverage.Repo{FS: root.FS()}); err != nil {
		var joined interface{ Unwrap() []error }
		problems := []error{err}
		if errors.As(err, &joined) {
			problems = joined.Unwrap()
		}
		for _, problem := range problems {
			regressions = append(regressions, "網羅の記録の検査失敗: "+problem.Error())
		}
	}
	return regressions, nil
}
