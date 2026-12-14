package ledger

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
)

func readMod(fsys fs.FS) (*modfile.File, error) {
	data, err := fs.ReadFile(fsys, "go.mod")
	if err != nil {
		return nil, err
	}
	mod, err := modfile.Parse("go.mod", data, nil)
	if err != nil {
		return nil, err
	}
	if mod.Go == nil || mod.Module == nil {
		return nil, fmt.Errorf("go.mod: go and module directives are required")
	}
	return mod, nil
}

func replacements(fsys fs.FS, mod *modfile.File) ([]string, error) {
	dirs := make([]string, 0, len(mod.Replace))
	for _, r := range mod.Replace {
		target := path.Clean(r.New.Path)
		if r.New.Version != "" || !strings.HasPrefix(r.New.Path, "./") || !fs.ValidPath(target) || target == "." {
			return nil, fmt.Errorf("go.mod replacement %q must be a local directory within the repository", r.New.Path)
		}
		info, err := fs.Stat(fsys, target)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("go.mod replacement %q is not a directory", target)
		}
		dirs = append(dirs, target)
	}
	return dirs, nil
}

func hashTCB(fsys fs.FS, mod *modfile.File, leanFiles []string) (TCB, error) {
	tcb := TCB{
		Go:         mod.Go.Version,
		FileHashes: make(map[string]string),
		Gates: map[string]string{
			"assure: analyzers, ledger, bounded checks, library race":         "CI",
			"assure-delta: base analyzer and regenerated PR merge ledger":     "CI",
			"existing lint, pure-package race, fuzz, TLC, vulnerability scan": "CI",
			"full tests and full race":                                        "mini only",
		},
	}
	files := []string{"go.mod", "go.sum", "tools/assure/go.mod", "tools/assure/go.sum",
		".golangci.yml", "scripts/assure.sh", "scripts/test-go.py", "docs/formal/APPROVERS"}
	if len(leanFiles) > 0 {
		files = append(files, leanFiles...)
		tcb.Gates["Lean: kernel audit and Go differential test (linux/amd64, darwin/arm64)"] = "CI"
	}
	for _, name := range append(slices.Clone(files), ".github/workflows/ci.yml") {
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return tcb, err
		}
		tcb.FileHashes[name] = sha(data)
	}
	replace, err := replacements(fsys, mod)
	if err != nil {
		return tcb, err
	}
	for _, dir := range append([]string{".github/workflows", "tools/assure", "internal/assure", "internal/teststate"}, replace...) {
		err := fs.WalkDir(fsys, dir, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return nil
			}
			if !entry.Type().IsRegular() {
				return fmt.Errorf("non-regular input in trusted tree: %s", name)
			}
			files = append(files, name)
			return nil
		})
		if err != nil {
			return tcb, err
		}
	}
	tcb.ToolInputs, err = hashFiles(fsys, files)
	return tcb, err
}

func hashFiles(fsys fs.FS, files []string) (Digest, error) {
	slices.Sort(files)
	files = slices.Compact(files)
	h := sha256.New()
	for _, name := range files {
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return Digest{}, err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", name, len(data))
		h.Write(data)
	}
	return Digest{fmt.Sprintf("%x", h.Sum(nil)), files}, nil
}

func TrustedPaths(fsys fs.FS) ([]string, error) {
	mod, err := readMod(fsys)
	if err != nil {
		return nil, err
	}
	dirs, err := replacements(fsys, mod)
	if err != nil {
		return nil, err
	}
	for i := range dirs {
		dirs[i] += "/"
	}
	if _, err := fs.Stat(fsys, strings.TrimSuffix(leanRoot, "/")); err == nil {
		inputs, err := leanInputs(fsys)
		if err != nil {
			return nil, err
		}
		dirs = append(dirs, inputs...)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return append(dirs, "tools/assure/", ".github/workflows/", "internal/assure/", "internal/teststate/",
		".golangci.yml", "scripts/assure.sh", "scripts/test-go.py", "go.mod", "go.sum",
		"docs/formal/APPROVERS", "docs/formal/ASSUMPTIONS.md", "docs/formal/COVERAGE.json",
		// TLA+ models and the script that judges their results: weakening a
		// model or the judge must need the same approval as weakening a check.
		"scripts/tlc.sh", "docs/formal/relay-slots/"), nil
}
