package guard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The guard checks a command between two commands of one pipeline. Bash 3.2
// used to wait there for the earlier command too, which was itself waiting for
// the later command to read, so nothing ever ended. More than 100 KB is more
// than any pipe holds.
func TestBashRuntimePipelineDoesNotDeadlock(t *testing.T) {
	t.Parallel()
	binary := filepath.Join(t.TempDir(), "ikesu")
	guardBinary(t, binary)
	// Every reader below needs a check: a plain one would skip it.
	for name, script := range map[string]string{
		"top level":        `printf %s "$big" | command wc -c > count`,
		"substitution":     `n=$(printf %s "$big" | command wc -c); echo "$n" > count`,
		"file writer":      `printf %s "$big" > big; cat big | command wc -c > count`,
		"three commands":   `printf %s "$big" | command cat | command wc -c > count`,
		"function":         `f() { command wc -c; }; printf %s "$big" | f > count`,
		"pipefail errexit": `set -e -o pipefail; printf %s "$big" | command wc -c > count`,
		"stdout closed":    `exec >&-; printf %s "$big" | command wc -c > count`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachBash(t, func(t *testing.T, shell string) {
				root := t.TempDir()
				env := prepareGuardOptionsFixture(t, root, binary, shell)
				err, output := runGuardOptionsScript(t, root, shell, env, nil, "printf -v big %200000s x\n"+script+"\necho survived > result\n")
				if err != nil {
					t.Fatalf("shell did not survive: %v\n%s", err, output)
				}
				if data, err := os.ReadFile(filepath.Join(root, "count")); err != nil || strings.TrimSpace(string(data)) != "200000" {
					t.Fatalf("count=%q err=%v\n%s", data, err, output)
				}
				if _, err := os.Stat(filepath.Join(root, "result")); err != nil {
					t.Fatalf("the script did not go on: %v\n%s", err, output)
				}
			})
		})
	}
}

// A refusal still stops the shell, in every place of a pipeline and when the
// check cannot start. Nothing after it runs.
func TestBashRuntimePipelineRefusalStops(t *testing.T) {
	t.Parallel()
	binary := filepath.Join(t.TempDir(), "ikesu")
	guardBinary(t, binary)
	for name, script := range map[string]string{
		"reader":        `printf %s "$big" | rm "$PWD/home/../victim"`,
		"writer":        `rm "$PWD/home/../victim" | cat`,
		"substitution":  `x=$(printf %s "$big" | rm "$PWD/home/../victim")`,
		"stdout closed": `exec >&-; rm "$PWD/home/../victim"`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachBash(t, func(t *testing.T, shell string) {
				root := t.TempDir()
				env := prepareGuardOptionsFixture(t, root, binary, shell)
				err, output := runGuardOptionsScript(t, root, shell, env, nil, "printf -v big %200000s x\n"+script+"\necho ran > after\n")
				assertGuardOptionsStopped(t, root, err, output)
			})
		})
	}
	t.Run("no file descriptors left for the check", func(t *testing.T) {
		t.Parallel()
		eachBash(t, func(t *testing.T, shell string) {
			root := t.TempDir()
			env := prepareGuardOptionsFixture(t, root, binary, shell)
			err, output := runGuardOptionsScript(t, root, shell, env, nil, "ulimit -n 4\ncommand rm \"$PWD/home/../victim\"\necho ran > after\n")
			if err == nil {
				t.Fatalf("the shell went on without a check\n%s", output)
			}
			if data, err := os.ReadFile(filepath.Join(root, "victim")); err != nil || string(data) != "unchanged" {
				t.Fatalf("victim changed: %q, %v\n%s", data, err, output)
			}
			if _, err := os.Stat(filepath.Join(root, "after")); !os.IsNotExist(err) {
				t.Fatalf("a later line ran: %v\n%s", err, output)
			}
		})
	})
}

// The check borrows descriptor 9. A script that uses it keeps its own file.
func TestBashRuntimeCheckKeepsDescriptorNine(t *testing.T) {
	t.Parallel()
	binary := filepath.Join(t.TempDir(), "ikesu")
	guardBinary(t, binary)
	eachBash(t, func(t *testing.T, shell string) {
		root := t.TempDir()
		env := prepareGuardOptionsFixture(t, root, binary, shell)
		err, output := runGuardOptionsScript(t, root, shell, env, nil, "exec 9> nine\ncommand echo one >&9\ncommand echo shown\ncommand echo two >&9\n")
		if data, readErr := os.ReadFile(filepath.Join(root, "nine")); err != nil || readErr != nil || string(data) != "one\ntwo\n" || output != "shown\n" {
			t.Fatalf("nine=%q output=%q err=%v readErr=%v", data, output, err, readErr)
		}
	})
}

// The reason for a refusal still reaches the shell's own stdout when stderr is
// discarded, although the check now runs in a command substitution.
func TestBashRuntimeRefusalReasonReachesStdout(t *testing.T) {
	t.Parallel()
	binary := filepath.Join(t.TempDir(), "ikesu")
	guardBinary(t, binary)
	eachBash(t, func(t *testing.T, shell string) {
		root := t.TempDir()
		env := prepareGuardOptionsFixture(t, root, binary, shell)
		err, output := runGuardOptionsScript(t, root, shell, env, nil, "exec 2>/dev/null\ncommand rm \"$PWD/home/../victim\"\necho ran > after\n")
		assertGuardOptionsStopped(t, root, err, output)
		if !strings.Contains(output, "標準エラーが捨てられている") {
			t.Fatalf("no notice on stdout: %q", output)
		}
	})
}
