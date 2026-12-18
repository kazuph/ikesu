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
	{"toggle_sidebar_visible", "cmd+shift+["},
	{"toggle_right_sidebar_visible", "cmd+shift+]"},
}

// WithDesktopKeys adds DesktopKeyDefaults to the actions the user left at
// their defaults. The user's own keys win: an action they set (or turned
// off) keeps only theirs, and a default ⌘ key that one of their keys (or the
// prefix, or a custom command) already takes is left out; of cmd+1..9 only
// the taken digits are. An action's default keys (prefix+/ for search) stay.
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
	free := func(chord Chord) bool {
		return !slices.ContainsFunc(taken, func(prev Chord) bool { return chordsOverlap(prev, chord) })
	}
	for _, d := range DesktopKeyDefaults {
		if c.userSetAction(d.Action) {
			continue
		}
		chord, err := ParseChord(d.Key)
		if err != nil {
			continue
		}
		var keys Bindings
		if free(chord) {
			taken = append(taken, chord)
			keys = Bindings{d.Key}
		} else if chord.Indexed {
			for code := '1'; code <= '9'; code++ {
				digit := Chord{Key: chord.Key, Prefix: chord.Prefix}
				digit.Key.Code = code
				if free(digit) {
					taken = append(taken, digit)
					keys = append(keys, CanonicalChord(digit, string(code)))
				}
			}
		}
		if len(keys) == 0 {
			continue
		}
		if d.Action != "workspace_search" {
			// WorkspaceSearchBindings adds prefix+/ to a configured key.
			for _, spec := range c.ActionBindings(d.Action) {
				if spec != "" {
					keys = append(keys, spec)
				}
			}
		}
		out.Keys.Actions[d.Action] = keys
	}
	return out
}

func (c Config) prefixSpec() string {
	if c.Keys.Prefix == "" {
		return "ctrl+b"
	}
	return c.Keys.Prefix
}

// userSetAction reports whether the user's file gives the action keys of
// its own or turns it off. A config without that record (from an older
// ikesu) counts an action whose keys differ from its defaults.
func (c Config) userSetAction(name string) bool {
	if c.Keys.Explicit != nil {
		return c.Keys.Explicit[name] || (name == "switch_workspace" && c.Keys.Indexed.Workspaces != "")
	}
	return !slices.Equal(c.ActionBindings(name), ActionDefaults[name])
}
