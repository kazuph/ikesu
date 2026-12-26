package guard

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
)

const endedSnapshot = "declare -- HOME=\"/home/u\"\n" +
	"declare -- lookalike=\"nul\n\\\\0\n\"\n" +
	"declare -- quoted=$'a\\000\\n'\n" +
	"declare -a list=([0]=\"x\" [1]=\"declare -- HOME=\\\"/evil\\\"\")\n"

var snapshotEnds = map[string]string{"IKESU_GUARD_SNAPSHOT_END": "nul"}

func TestReadShellVariablesNeedsTheEnd(t *testing.T) {
	t.Parallel()
	read := func(data string) Input {
		return ReadShellVariables(Input{Env: snapshotEnds}, strings.NewReader(data))
	}
	whole := read(endedSnapshot + "\x00\n")
	if want := WithShellVariables(Input{}, strings.NewReader(endedSnapshot)); whole.snapshotCut || !reflect.DeepEqual(whole.shellVariables, want.shellVariables) || !reflect.DeepEqual(whole.shellArrays, want.shellArrays) || whole.shellVariables["HOME"] != "/home/u" {
		t.Fatalf("complete variables were read as %#v (cut %v)", whole.shellVariables, whole.snapshotCut)
	}
	if none := read("\x00\n"); none.snapshotCut || none.shellVariables == nil {
		t.Fatal("a line that reads no variables was taken for a cut one")
	}
	// Every place the data can be cut, the empty one included.
	data := endedSnapshot + "\x00\n"
	for n := range len(data) {
		if got := read(data[:n]); !got.snapshotCut || len(got.shellVariables) != 0 || len(got.shellArrays) != 0 {
			t.Fatalf("cut after %d bytes: cut=%v variables=%#v", n, got.snapshotCut, got.shellVariables)
		}
	}
	for name, data := range map[string]string{
		"text after the end": endedSnapshot + "\x00\ndeclare -- X=\"1\"\n",
		"two ends":           endedSnapshot + "\x00\n\x00\n",
		"end as text":        endedSnapshot + "\\0\n",
	} {
		if !read(data).snapshotCut {
			t.Errorf("%s was accepted", name)
		}
	}
	// A shell started under an older guard sends no end and does not say it does.
	if old := ReadShellVariables(Input{}, strings.NewReader(endedSnapshot)); old.snapshotCut || old.shellVariables["HOME"] != "/home/u" {
		t.Fatal("variables of an older hook were refused")
	}
}

func TestCutSnapshotStopsWithoutAsking(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	a := NewAssets(root, "p1", "/usr/bin/true", Config{})
	env, err := a.Prepare([]string{"HOME=" + root, "PATH=/usr/bin:/bin", "IKESU_PANE_ID=p1", "IKESU_SOCKET_PATH=" + root + "/socket"}, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Sync("codex"); err != nil {
		t.Fatal(err)
	}
	i := Input{Cwd: root, Env: EnvMap(env)}
	i.Env["IKESU_GUARD_SNAPSHOT_END"] = "nul"
	asked := false
	await := func(api.DecisionCreateParams, time.Duration) (api.Decision, error) {
		asked = true
		return api.Decision{}, nil
	}
	var out strings.Builder
	if !AuthorizeLine(Config{}, root, ReadShellVariables(i, strings.NewReader("\x00\n")), "true", &out, await) {
		t.Fatalf("a harmless line was stopped: %s", out.String())
	}
	if AuthorizeLine(Config{}, root, ReadShellVariables(i, strings.NewReader("declare -- X=\"1\"\n")), "true", &out, await) {
		t.Fatal("a line with cut variables was allowed")
	}
	if asked || !strings.Contains(out.String(), "最後まで届かず") {
		t.Fatalf("asked=%v output=%q", asked, out.String())
	}
	for _, name := range []string{"decisions.jsonl", "asks.jsonl"} {
		if data, err := os.ReadFile(filepath.Join(root, "guard", name)); err != nil || !strings.Contains(string(data), "shell-snapshot") {
			t.Errorf("%s has no record: %q, %v", name, data, err)
		}
	}
}

// The real hook, the real shells and the real CLI: whichever part of sending
// the variables breaks, the shell stops; otherwise the script runs to its end.
func TestBashRuntimeSnapshotCutStops(t *testing.T) {
	t.Parallel()
	binary := filepath.Join(t.TempDir(), "ikesu")
	guardBinary(t, binary)
	const list, item, end = "builtin compgen -v |", `builtin declare -p "$_ikesu_guard_snapshot_name" ||`, `builtin printf '\0\n'`
	for name, tc := range map[string]struct {
		before, after string
		runs          bool
	}{
		"unchanged":                 {list, list, true},
		"a variable cannot be read": {item, "builtin false ||", true},
		"list ends early":           {list, "{ builtin compgen -v; exit 9; } |", false},
		"writer ends early":         {item, `[[ $_ikesu_guard_snapshot_name != HOME ]] || exit 9; ` + item, false},
		"writer is killed":          {item, `[[ $_ikesu_guard_snapshot_name != HOME ]] || /bin/sh -c 'kill -KILL $PPID'; ` + item, false},
		"end is missing":            {end, "exit 0", false},
		"end is only text":          {end, `builtin printf '%s\n' '\0'`, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachBash(t, func(t *testing.T, shell string) {
				root := t.TempDir()
				env := EnvMap(prepareGuardOptionsFixture(t, root, binary, shell))
				replace := func(path, before, after, to string) {
					data, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					if strings.Count(string(data), before) != 1 {
						t.Fatalf("expected one %q in %s", before, path)
					}
					if err := os.WriteFile(to, []byte(strings.Replace(string(data), before, after, 1)), 0600); err != nil {
						t.Fatal(err)
					}
				}
				payload, loader := filepath.Join(root, "payload"), filepath.Join(root, "loader")
				replace(env["BASH_ENV"]+".current", tc.before, tc.after, payload)
				replace(env["BASH_ENV"], `source "$_ikesu_guard_generation/bash-env.current"`, "source "+quote(payload), loader)
				env["BASH_ENV"] = loader
				script := "nul=$'nul\\n\\\\0\\n'\nset -e\ncommand true \"$nul\" \"$HOME\"\nprintf done > result\n"
				output, err := runGuardPipeScript(t, root, shell, environment(env), script)
				_, statErr := os.Stat(filepath.Join(root, "result"))
				if ran := err == nil && statErr == nil; ran != tc.runs {
					t.Fatalf("ran=%v, want %v: %v\n%s", ran, tc.runs, err, output)
				}
				if !tc.runs && !strings.Contains(output, "最後まで届かず") {
					t.Fatalf("no reason was shown: %s", output)
				}
			})
		})
	}
}
