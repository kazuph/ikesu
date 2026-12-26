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

func TestReadShellVariablesNeedsTheEnd(t *testing.T) {
	t.Parallel()
	read := func(data string) Input {
		return ReadShellVariables(Input{}, strings.NewReader(data), true)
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
		"end inside a line":  endedSnapshot + "declare -- X=abc\x00\n",
		"end inside a quote": endedSnapshot + "declare -- X=\"abc\x00\n",
	} {
		if !read(data).snapshotCut {
			t.Errorf("%s was accepted", name)
		}
	}
	// A shell started under an older guard sends no end and does not say it does.
	if old := ReadShellVariables(Input{}, strings.NewReader(endedSnapshot), false); old.snapshotCut || old.shellVariables["HOME"] != "/home/u" {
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
	asked := false
	await := func(api.DecisionCreateParams, time.Duration) (api.Decision, error) {
		asked = true
		return api.Decision{}, nil
	}
	var out strings.Builder
	if !AuthorizeLine(Config{}, root, ReadShellVariables(i, strings.NewReader("\x00\n"), true), "true", &out, await) {
		t.Fatalf("a harmless line was stopped: %s", out.String())
	}
	if AuthorizeLine(Config{}, root, ReadShellVariables(i, strings.NewReader("declare -- X=\"1\"\n"), true), "true", &out, await) {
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
	const list, end = "{ builtin compgen -v &&", `builtin printf '\0\n'`
	const name, item = "IFS= builtin read -r _ikesu_guard_snapshot_name", `builtin declare -p "$_ikesu_guard_snapshot_name"`
	const posix = "&& builtin printf .)"
	for label, tc := range map[string]struct {
		before, after string
		runs          bool
	}{
		"unchanged":                 {list, list, true},
		"a variable cannot be read": {item, `{ [[ $_ikesu_guard_snapshot_name != HOME ]] && ` + item + `; }`, false},
		"list ends early":           {list, "{ builtin compgen -v; exit 9;", false},
		"writer ends early":         {item, `[[ $_ikesu_guard_snapshot_name != HOME ]] || exit 9; ` + item, false},
		"writer is killed":          {item, `[[ $_ikesu_guard_snapshot_name != HOME ]] || /bin/sh -c 'kill -KILL $PPID'; ` + item, false},
		"end is missing":            {end, "exit 0", false},
		"older hook":                {end, "exit 0", true},
		"reading names ends early":  {name, "{ [[ ${_ikesu_guard_snapshot_name-} != HOME ]] && " + name + "; }", false},
		"no name is read":           {name, "builtin false", false},
		"posix mode":                {posix, posix, true},
		"posix value ends early":    {posix, ")", false},
		"end is only text":          {end, `builtin printf '%s\n' '\0'`, false},
	} {
		t.Run(label, func(t *testing.T) {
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
				if label == "older hook" {
					current := env["BASH_ENV"] + ".current"
					replace(current, " --snapshot-end nul", "", current)
				}
				payload, loader := filepath.Join(root, "payload"), filepath.Join(root, "loader")
				replace(env["BASH_ENV"]+".current", tc.before, tc.after, payload)
				replace(env["BASH_ENV"], `source "$_ikesu_guard_generation/bash-env.current"`, "source "+quote(payload), loader)
				env["BASH_ENV"] = loader
				script := "nul=$'nul\\n\\\\0\\n'\nset -e\ncommand true \"$nul\" \"$HOME\"\nprintf done > result\n"
				if strings.HasPrefix(label, "posix") {
					script = "set -o posix\n" + script
				}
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

// Whatever a script or the caller does with variables, the check still expects
// the end, and a script that only uses such a name is not stopped.
func TestBashRuntimeSnapshotEndCannotBeHidden(t *testing.T) {
	t.Parallel()
	binary := filepath.Join(t.TempDir(), "ikesu")
	guardBinary(t, binary)
	const name = "IKESU_GUARD_SNAPSHOT_END"
	for label, tc := range map[string]struct {
		lead string
		env  map[string]string
	}{
		"other value":          {lead: name + "=old\nexport " + name + "\n"},
		"readonly":             {lead: "readonly " + name + "=old\n"},
		"readonly, posix mode": {lead: "set -o posix\nreadonly " + name + "=old\n"},
		"readonly, strict":     {lead: "set -euo pipefail\nreadonly " + name + "=old\n"},
		"name of the reason":   {env: map[string]string{"AI_GUARD_REQUEST_ENV_NAME": name, name: "理由"}},
	} {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			eachBash(t, func(t *testing.T, shell string) {
				for _, cut := range []bool{false, true} {
					root := t.TempDir()
					env := EnvMap(prepareGuardOptionsFixture(t, root, binary, shell))
					for key, value := range tc.env {
						env[key] = value
					}
					if cut {
						// The end is missing on the last check, as when the writer was
						// killed: the lines that set the name were judged before.
						current := env["BASH_ENV"] + ".current"
						data, err := os.ReadFile(current)
						if err != nil {
							t.Fatal(err)
						}
						loader, err := os.ReadFile(env["BASH_ENV"])
						if err != nil {
							t.Fatal(err)
						}
						payload := filepath.Join(root, "payload")
						if err := os.WriteFile(payload, []byte(strings.Replace(string(data), `builtin printf '\0\n'`, `case "$1" in (*HOME*) exit 0;; esac; builtin printf '\0\n'`, 1)), 0600); err != nil {
							t.Fatal(err)
						}
						env["BASH_ENV"] = filepath.Join(root, "loader")
						if err := os.WriteFile(env["BASH_ENV"], []byte(strings.Replace(string(loader), `source "$_ikesu_guard_generation/bash-env.current"`, "source "+quote(payload), 1)), 0600); err != nil {
							t.Fatal(err)
						}
					}
					output, err := runGuardPipeScript(t, root, shell, environment(env), tc.lead+"command true \"$HOME\"\nprintf done > result\n")
					_, statErr := os.Stat(filepath.Join(root, "result"))
					if ran := err == nil && statErr == nil; ran == cut {
						t.Fatalf("cut=%v ran=%v: %v\n%s", cut, ran, err, output)
					}
				}
			})
		})
	}
}

// A variable that Bash lists but cannot print would stop every line, so none
// of the kinds a script can make may be one.
func TestBashRuntimeEveryVariableCanBeSent(t *testing.T) {
	t.Parallel()
	binary := filepath.Join(t.TempDir(), "ikesu")
	guardBinary(t, binary)
	eachBash(t, func(t *testing.T, shell string) {
		for _, mode := range []string{"", "set -o posix\n", "set -euo pipefail\n", "set -x\n"} {
			root := t.TempDir()
			script := mode + `declare -a list; declare -i number; declare unset_name; readonly fixed=1; export exported
empty=; lines=$'a\nb'; sparse[7]=x; gone=1; unset gone; bytes=$'\377\001'
if [[ $BASH_VERSION == [5-9]* ]]; then declare -A map; declare -A full=([k]=v); declare -l lower=A; fi
f() { local bare; local -i count; local -a items; local IFS=; command true "$HOME" "${empty}"; }
f
for i in 1; do command true "$lines" "${sparse[7]}"; done
printf done > result
`
			output, err := runGuardPipeScript(t, root, shell, prepareGuardOptionsFixture(t, root, binary, shell), script)
			if _, statErr := os.Stat(filepath.Join(root, "result")); err != nil || statErr != nil {
				t.Errorf("%q: %v\n%s", mode, err, output)
			}
		}
	})
}

// The check learns to expect the end from its arguments only: a variable set for
// it would replace the script's own value of that name in the judgement.
func TestBashHookAnnouncesSnapshotEndOutsideVariables(t *testing.T) {
	t.Parallel()
	binary := filepath.Join(t.TempDir(), "ikesu")
	guardBinary(t, binary)
	eachBash(t, func(t *testing.T, shell string) {
		root := t.TempDir()
		env := EnvMap(prepareGuardOptionsFixture(t, root, binary, shell))
		hook, err := os.ReadFile(env["BASH_ENV"] + ".current")
		if err != nil {
			t.Fatal(err)
		}
		loader, err := os.ReadFile(env["BASH_ENV"])
		if err != nil {
			t.Fatal(err)
		}
		// Record the environment the check starts with, just before it starts.
		before, after, found := strings.Cut(string(hook), " guard line --via bash-debug ")
		if !found {
			t.Fatal("the hook starts no check")
		}
		start := strings.LastIndex(before, "\n") + 1
		seen, payload := filepath.Join(root, "seen"), filepath.Join(root, "payload")
		changed := before[:start] + "/usr/bin/env > " + quote(seen) + "\n" + before[start:] + " guard line --via bash-debug " + after
		if err := os.WriteFile(payload, []byte(changed), 0600); err != nil {
			t.Fatal(err)
		}
		env["BASH_ENV"] = filepath.Join(root, "loader")
		if err := os.WriteFile(env["BASH_ENV"], []byte(strings.Replace(string(loader), `source "$_ikesu_guard_generation/bash-env.current"`, "source "+quote(payload), 1)), 0600); err != nil {
			t.Fatal(err)
		}
		output, err := runGuardPipeScript(t, root, shell, environment(env), "command true \"$HOME\"\n")
		data, readErr := os.ReadFile(seen)
		if err != nil || readErr != nil {
			t.Fatalf("%v %v\n%s", err, readErr, output)
		}
		if strings.Contains(string(data), "SNAPSHOT_END") {
			t.Fatalf("the check was started with:\n%s", data)
		}
	})
}
