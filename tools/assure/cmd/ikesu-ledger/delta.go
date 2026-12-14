package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"regexp"
	"strconv"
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
		if opts.comments != "" {
			return errors.New("comment approvals require independently generated head evidence")
		}
		if err := json.Unmarshal(current, &next); err != nil {
			return fmt.Errorf("head trust ledger: %w", err)
		}
	}
	paths, err := changedTrustedPaths(opts, root)
	if err != nil {
		return err
	}
	changes := ledger.Compare(previous, next, paths)
	regressions, err := coverageRegressions(opts, base, root)
	if err != nil {
		return err
	}
	changes.Expansion = append(changes.Expansion, regressions...)
	if err := writeSummary(os.Stdout, changes.Summary()); err != nil {
		return err
	}
	if len(changes.Expansion) == 0 {
		return nil
	}
	if opts.repo != "" || opts.pr != "" {
		return approve(opts, base, changes)
	}
	return errors.New("信頼面の拡大")
}

var repositoryName = regexp.MustCompile(`^[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+$`)

func approve(opts options, base string, changes ledger.Changes) error {
	pr, err := strconv.Atoi(opts.pr)
	if err != nil || pr <= 0 || !repositoryName.MatchString(opts.repo) {
		return errors.New("approval requires a repository and a positive PR number")
	}
	headRef := opts.approvalHead
	if headRef == "" {
		headRef = opts.head
	}
	head, err := commit(opts.root, headRef)
	if err != nil {
		return err
	}
	digest, err := changes.Digest()
	if err != nil {
		return err
	}
	line := fmt.Sprintf("assure-approve repo=%s pr=%d base=%s head=%s delta=%s", opts.repo, pr, base, head, digest)
	if opts.comments != "" {
		identity, err := git(opts.root, "show", base+":docs/formal/APPROVERS")
		if err != nil {
			return err
		}
		data, err := os.ReadFile(opts.comments)
		if err != nil {
			return err
		}
		login, id, err := approvedBy(identity, data, line)
		if err != nil {
			return err
		}
		if id != 0 {
			return writeSummary(os.Stdout, fmt.Sprintf("承認コメント: %s (ID %d)\n", login, id))
		}
	}
	fmt.Println(line)
	return errors.New("信頼面の拡大には指定された承認コメントが必要")
}

func approvedBy(identities, data []byte, line string) (string, uint64, error) {
	allowed := make(map[uint64]bool)
	for _, entry := range strings.Split(strings.TrimSuffix(string(identities), "\n"), "\n") {
		id, err := strconv.ParseUint(entry, 10, 64)
		if err != nil || id == 0 {
			return "", 0, errors.New("APPROVERS must contain one positive numeric ID per line")
		}
		allowed[id] = true
	}
	var pages [][]struct {
		Body string
		User struct {
			ID    uint64
			Login string
		}
	}
	if err := json.Unmarshal(data, &pages); err != nil || pages == nil {
		return "", 0, fmt.Errorf("invalid paginated GitHub comments: %w", err)
	}
	for _, page := range pages {
		for _, comment := range page {
			if comment.Body == line && allowed[comment.User.ID] {
				return comment.User.Login, comment.User.ID, nil
			}
		}
	}
	return "", 0, nil
}

// coverageRegressions compares docs/formal/COVERAGE.json between the base and
// the audited tree. A removed entry, a weaker class, dropped evidence or a
// dropped CI run configuration widens what is trusted without a check, so
// each one needs the owner's approval like any other expansion.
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
	return coverage.Regressions(previous, next), nil
}
