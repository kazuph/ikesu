// Command ikesu-ledger generates, checks and compares the trust ledger.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/kazuph/ikesu/tools/assure/internal/coverage"
	"github.com/kazuph/ikesu/tools/assure/internal/ledger"
)

const ledgerPath = "docs/formal/TRUST_LEDGER.json"
const markdownPath = "docs/formal/TRUST_LEDGER.md"

type options struct {
	root, base, head, approvalHead, repo, pr, comments, receipt, testJSON, leanAudit string
	vet                                                                              []string
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: ikesu-ledger generate|check|coverage|delta|spec-packages|tcb|lean-source|lean-inputs [options]")
	}
	var opts options
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.StringVar(&opts.root, "root", ".", "repository root")
	flags.StringVar(&opts.base, "base", "", "Git ref or commit for the base")
	flags.StringVar(&opts.head, "head", "HEAD", "Git ref or commit for the audited tree")
	flags.StringVar(&opts.approvalHead, "approval-head", "", "PR head SHA for approvals (defaults to the audited tree)")
	flags.StringVar(&opts.repo, "repo", "", "PR repository (owner/name)")
	flags.StringVar(&opts.pr, "pr", "", "PR number")
	flags.StringVar(&opts.comments, "approval-comments", "", "all PR comment pages from the GitHub API")
	flags.StringVar(&opts.receipt, "proof-receipt", "", "JSON Lines from proof.Exhaust")
	flags.StringVar(&opts.testJSON, "test-json", "", "go test -json output")
	flags.StringVar(&opts.leanAudit, "lean-audit", "", "output from Lean Audit.lean")
	flags.Func("vet-json", "[target=]file (repeat once per target)", func(value string) error {
		opts.vet = append(opts.vet, value)
		return nil
	})
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %v", flags.Args())
	}
	root, err := filepath.Abs(opts.root)
	if err != nil {
		return err
	}
	opts.root = root
	fsys, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer fsys.Close()
	switch args[0] {
	case "lean-source", "lean-inputs":
		digest, err := ledger.LeanSourceInventory(fsys.FS())
		if err != nil {
			return err
		}
		if args[0] == "lean-source" {
			fmt.Println(digest.SHA256)
		} else {
			for _, name := range digest.Files {
				fmt.Println(name)
			}
		}
		return nil
	case "coverage":
		return checkCoverage(opts, fsys)
	case "tcb":
		paths, err := changedTrustedPaths(opts, fsys)
		if err != nil {
			return err
		}
		for _, path := range paths {
			fmt.Printf("TCB パス変更: %q\n", path)
		}
		return nil
	case "delta":
		return delta(opts, fsys)
	case "spec-packages":
		s, err := ledger.ReadSources(root, fsys.FS())
		if err != nil {
			return err
		}
		for _, dir := range s.PackageDirectories() {
			fmt.Println(dir)
		}
		return nil
	case "generate", "check":
		s, err := inventory(opts, fsys)
		if err != nil {
			return err
		}
		if len(s.Ledger.Lean) > 0 || opts.leanAudit != "" {
			if opts.leanAudit == "" {
				return errors.New("Lean proof inventory requires --lean-audit")
			}
			records, err := os.Open(opts.leanAudit)
			if err != nil {
				return err
			}
			if err := errors.Join(s.AddLeanAudit(records), records.Close()); err != nil {
				return err
			}
		}
		if args[0] == "check" && (len(s.Ledger.Checks) > 0 || opts.receipt != "" || opts.testJSON != "") {
			if err := proofCheck(opts, s); err != nil {
				return err
			}
		}
		json, err := s.JSON()
		if err != nil {
			return err
		}
		files := []struct {
			name string
			data []byte
		}{
			{ledgerPath, json}, {markdownPath, s.Markdown()},
		}
		var differences error
		for _, f := range files {
			if args[0] == "generate" {
				if err := fsys.WriteFile(f.name, f.data, 0644); err != nil {
					return err
				}
			} else if err := checkFile(fsys, f.name, f.data); err != nil {
				differences = errors.Join(differences, err)
			}
		}
		if differences == nil {
			fmt.Printf("%s: %d 件の例外、%d 件の有界全数検査、%d 件の Lean 定理\n",
				args[0], len(s.Ledger.EscapeHatches), len(s.Ledger.Checks), len(s.Ledger.Lean))
		}
		return differences
	default:
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
}

func inventory(opts options, root *os.Root) (*ledger.Scan, error) {
	if len(opts.vet) != len(ledger.Targets) {
		return nil, errors.New("provide both vet JSON files (linux/amd64 and darwin/arm64)")
	}
	scan, err := ledger.ReadSources(opts.root, root.FS())
	if err != nil {
		return nil, err
	}
	for i, input := range opts.vet {
		target := ledger.Targets[i]
		if name, file, ok := strings.Cut(input, "="); ok {
			target, input = name, file
		}
		f, err := os.Open(input)
		if err != nil {
			return nil, err
		}
		err = errors.Join(scan.AddVet(target, f), f.Close())
		if err != nil {
			return nil, err
		}
	}
	return scan, nil
}

func proofCheck(opts options, s *ledger.Scan) error {
	if opts.receipt == "" || opts.testJSON == "" {
		return errors.New("proof verification requires both --proof-receipt and --test-json")
	}
	receipt, err := os.Open(opts.receipt)
	if err != nil {
		return err
	}
	defer receipt.Close()
	tests, err := os.Open(opts.testJSON)
	if err != nil {
		return err
	}
	defer tests.Close()
	return s.VerifyProofs(receipt, tests)
}

func checkFile(root *os.Root, name string, data []byte) error {
	existing, err := root.ReadFile(name)
	if err != nil {
		return err
	}
	if bytes.Equal(data, existing) {
		return nil
	}
	cmd := exec.Command("diff", "-u", "-L", name, "-L", name+" (generated)", filepath.Join(root.Name(), name), "-")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(data), os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		var status *exec.ExitError
		if !errors.As(err, &status) || status.ExitCode() != 1 {
			return fmt.Errorf("diff %s: %w", name, err)
		}
	}
	return fmt.Errorf("%s: generated ledger differs", name)
}

func writeSummary(w io.Writer, summary string) error {
	fmt.Fprint(w, summary)
	name := os.Getenv("GITHUB_STEP_SUMMARY")
	if name == "" {
		return nil
	}
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(f, summary)
	return errors.Join(err, f.Close())
}

// checkCoverage validates docs/formal/COVERAGE.json against the repository.
// With --lean-audit, Lean evidence must name a theorem the audit printed.
func checkCoverage(opts options, root *os.Root) error {
	data, err := root.ReadFile(coverage.Path)
	if err != nil {
		return err
	}
	l, err := coverage.Parse(data)
	if err != nil {
		return err
	}
	repo := coverage.Repo{FS: root.FS()}
	if opts.leanAudit != "" {
		audit, err := os.ReadFile(opts.leanAudit)
		if err != nil {
			return err
		}
		repo.LeanTheorems = map[string]bool{}
		for _, line := range strings.Split(string(audit), "\n") {
			name, _, ok := strings.Cut(line, "\t")
			if ok && name != "source-sha256" {
				repo.LeanTheorems[name] = true
			}
		}
	}
	if err := coverage.Check(l, repo); err != nil {
		return err
	}
	counts := map[coverage.Class]int{}
	for _, e := range l.Entries {
		counts[e.Class]++
	}
	fmt.Printf("coverage: %d entries (proven %d, bounded %d, tested %d, unverified %d), %d exclusions\n",
		len(l.Entries), counts[coverage.Proven], counts[coverage.Bounded], counts[coverage.Tested], counts[coverage.Unverified], len(l.Exclusions))
	return nil
}
