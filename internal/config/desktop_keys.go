package config

import (
	"maps"
	"os"
	"slices"
)

// DesktopAppEnv is set by Ikesu.app on the ikesu it runs in its terminal.
const DesktopAppEnv = "IKESU_DESKTOP_APP"

// DesktopApp reports whether this ikesu runs inside Ikesu.app.
func DesktopApp() bool { return os.Getenv(DesktopAppEnv) == "1" }

// DesktopKeyDefaults are the ⌘ keys Ikesu.app adds to actions the user has
// not assigned, in the order they are tried. A plain terminal has none of
// them (⌘ seldom reaches a program there).
var DesktopKeyDefaults = []struct{ Action, Key string }{
	{"switch_workspace", "cmd+1..9"},
	{"next_workspace", "cmd+j"},
	{"previous_workspace", "cmd+k"},
	{"focus_history_back", "cmd+["},
	{"focus_history_forward", "cmd+]"},
	{"workspace_search", "cmd+f"},
	{"zoom_focus_cycle", "cmd+z"},
	{"toggle_sidebar", "cmd+shift+["},
	{"toggle_right_sidebar_visible", "cmd+shift+]"},
}

// WithDesktopKeys adds DesktopKeyDefaults to the actions the user left at
// their defaults. The user's own keys win: an action they set keeps only
// their keys, and a default ⌘ key that one of their keys (or the prefix, or
// a custom command) already takes is left out. An action's default keys
// (prefix+b for the left sidebar, prefix+/ for search) stay as well.
func (c Config) WithDesktopKeys() Config {
	out := c
	out.Keys.Actions = maps.Clone(c.Keys.Actions)
	if out.Keys.Actions == nil {
		out.Keys.Actions = map[string]Bindings{}
	}
	var taken []Chord
	if prefix, err := ParseChord(c.prefixSpec()); err == nil {
		taken = append(taken, prefix)
	}
	actions, commands := c.EffectiveKeys()
	for _, a := range actions {
		for _, spec := range a.Keys {
			if chord, err := ParseChord(spec); err == nil {
				taken = append(taken, chord)
			}
		}
	}
	for _, cmd := range commands {
		if chord, err := ParseChord(cmd.Key); err == nil {
			taken = append(taken, chord)
		}
	}
	for _, d := range DesktopKeyDefaults {
		if c.userSetAction(d.Action) {
			continue
		}
		chord, err := ParseChord(d.Key)
		if err != nil || slices.ContainsFunc(taken, func(prev Chord) bool { return chordsOverlap(prev, chord) }) {
			continue
		}
		taken = append(taken, chord)
		var bindings Bindings
		for _, spec := range c.ActionBindings(d.Action) {
			if spec != "" {
				bindings = append(bindings, spec)
			}
		}
		if d.Action == "workspace_search" {
			// WorkspaceSearchBindings adds prefix+/ to a configured key.
			bindings = nil
		}
		out.Keys.Actions[d.Action] = append(Bindings{d.Key}, bindings...)
	}
	return out
}

func (c Config) prefixSpec() string {
	if c.Keys.Prefix == "" {
		return "ctrl+b"
	}
	return c.Keys.Prefix
}

// userSetAction reports whether the user's config gives the action keys
// other than its defaults (including the older key names some actions still
// accept). Decoding fills every action in, so presence alone says nothing.
func (c Config) userSetAction(name string) bool {
	return !slices.Equal(c.ActionBindings(name), ActionDefaults[name])
}
