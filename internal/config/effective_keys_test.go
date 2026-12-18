package config

import (
	"reflect"
	"testing"
)

func effectiveFrom(t *testing.T, toml string) ([]EffectiveAction, []EffectiveCommand) {
	t.Helper()
	c, err := Decode([]byte(toml))
	if err != nil {
		t.Fatal(err)
	}
	return c.EffectiveKeys()
}

func actionKeys(actions []EffectiveAction) map[string][]string {
	out := map[string][]string{}
	for _, a := range actions {
		out[a.Action] = a.Keys
	}
	return out
}

// The sheet must show the key the screen runs, with every modifier, and
// only once: a command owns its key, the first of two commands on one key
// wins, the legacy fullscreen name and keys the prefix takes are left out.
func TestEffectiveKeysFollowTheScreen(t *testing.T) {
	t.Parallel()
	actions, commands := effectiveFrom(t, `
[keys]
prefix = "cmd+p"
next_workspace = "cmd+j"
previous_workspace = "cmd+J"
focus_history_back = "cmd+meta+["
fullscreen = "cmd+k"
zoom = "cmd+z"
new_tab = "cmd+p"
[[keys.command]]
key = "cmd+g"
type = "shell"
command = "lazygit"
[[keys.command]]
key = "super+g"
type = "shell"
command = "tig"
`)
	got := actionKeys(actions)
	for name, want := range map[string][]string{
		"next_workspace":     {"cmd+j"},
		"previous_workspace": {"shift+cmd+j"},
		"focus_history_back": {"alt+cmd+["},
		"zoom":               {"cmd+z"},
	} {
		if !reflect.DeepEqual(got[name], want) {
			t.Errorf("%s = %v, want %v", name, got[name], want)
		}
	}
	if _, ok := got["fullscreen"]; ok {
		t.Errorf("legacy fullscreen listed: %v", got["fullscreen"])
	}
	if keys, ok := got["new_tab"]; ok {
		t.Errorf("a key the prefix takes is listed for new_tab: %v", keys)
	}
	if len(commands) != 1 || commands[0].Command != "lazygit" || commands[0].Key != "cmd+g" {
		t.Errorf("commands = %+v, want only the first on cmd+g", commands)
	}
	for _, a := range actions {
		if len(a.Action) > 9 && a.Action[:9] == "navigate_" {
			t.Errorf("mode key listed: %+v", a)
		}
	}
}

func TestCanonicalChord(t *testing.T) {
	t.Parallel()
	for spec, want := range map[string]string{
		"cmd+1..9":        "cmd+1..9",
		"Super+Shift+X":   "shift+cmd+x",
		"cmd+J":           "shift+cmd+j",
		"hyper+cmd+minus": "cmd+hyper+minus",
		"prefix+c":        "prefix+c",
		" ctrl+option+k ": "ctrl+alt+k",
	} {
		chord, err := ParseChord(spec)
		if err != nil {
			t.Fatal(spec, err)
		}
		if got := CanonicalChord(chord, spec); got != want {
			t.Errorf("%q → %q, want %q", spec, got, want)
		}
	}
}
