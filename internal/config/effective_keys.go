package config

import (
	"sort"
	"strings"

	uv "github.com/charmbracelet/ultraviolet"
)

// EffectiveAction is an action and the keys that run it in normal use.
type EffectiveAction struct {
	Action string
	Keys   []string
}

// EffectiveCommand is a keys.command entry whose key runs it.
type EffectiveCommand struct {
	Key, Type, Description, Command string
}

// EffectiveKeys lists the keys that run something outside any mode, in the
// order the screen resolves them: custom commands first (the first of two on
// one key wins), then the actions. Keys are written in one canonical form
// ("ctrl+alt+shift+cmd+hyper+key", lower case, Shift spelled out), so a
// reader need not repeat ParseChord. Left out: the legacy fullscreen name,
// the navigate_* mode keys, keys that only the prefix itself would take, and
// keys a custom command or an earlier action already owns.
func (c Config) EffectiveKeys() ([]EffectiveAction, []EffectiveCommand) {
	prefixSpec := c.Keys.Prefix
	if prefixSpec == "" {
		prefixSpec = "ctrl+b"
	}
	prefix, prefixErr := ParseChord(prefixSpec)
	var taken []Chord
	claim := func(spec string) (string, bool) {
		chord, err := ParseChord(spec)
		if err != nil || prefixErr == nil && chordsOverlap(prefix, chord) {
			return "", false
		}
		for _, prev := range taken {
			if chordsOverlap(prev, chord) {
				return "", false
			}
		}
		taken = append(taken, chord)
		return CanonicalChord(chord, spec), true
	}
	var commands []EffectiveCommand
	for _, binding := range c.Keys.Command {
		if key, ok := claim(binding.Key); ok {
			commands = append(commands, EffectiveCommand{Key: key, Type: binding.Type, Description: binding.Description, Command: binding.Command})
		}
	}
	names := make([]string, 0, len(ActionDefaults))
	for name := range ActionDefaults {
		if name == "fullscreen" || name == "remote_image_paste" || strings.HasPrefix(name, "navigate_") {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	sort.SliceStable(names, func(i, j int) bool {
		_, iSet := c.Keys.Actions[names[i]]
		_, jSet := c.Keys.Actions[names[j]]
		return iSet && !jSet
	})
	var actions []EffectiveAction
	for _, name := range names {
		bindings := c.ActionBindings(name)
		if name == "workspace_search" {
			bindings = c.WorkspaceSearchBindings()
		}
		var keys []string
		for _, spec := range bindings {
			if spec == "" {
				continue
			}
			if key, ok := claim(spec); ok {
				keys = append(keys, key)
			}
		}
		if len(keys) > 0 {
			actions = append(actions, EffectiveAction{Action: name, Keys: keys})
		}
	}
	sort.SliceStable(actions, func(i, j int) bool { return actions[i].Action < actions[j].Action })
	return actions, commands
}

// CanonicalChord writes a parsed chord back in one form: the prefix, then
// ctrl, alt, shift, cmd and hyper in that order, then the key name as it
// was written (lower case), or 1..9 for an indexed chord.
func CanonicalChord(c Chord, spec string) string {
	var parts []string
	if c.Prefix {
		parts = append(parts, "prefix")
	}
	for _, m := range []struct {
		mod  uv.KeyMod
		name string
	}{{uv.ModCtrl, "ctrl"}, {uv.ModAlt, "alt"}, {uv.ModShift, "shift"}, {uv.ModSuper, "cmd"}, {uv.ModHyper, "hyper"}} {
		if c.Key.Mod.Contains(m.mod) {
			parts = append(parts, m.name)
		}
	}
	key := strings.ToLower(strings.TrimSpace(spec))
	if i := strings.LastIndex(key, "+"); i >= 0 && i < len(key)-1 {
		key = key[i+1:]
	}
	if c.Indexed {
		key = "1..9"
	}
	return strings.Join(append(parts, key), "+")
}
