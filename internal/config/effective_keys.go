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
	free := func(chord Chord, skipPrefix bool) bool {
		if !skipPrefix && prefixErr == nil && chordsOverlap(prefix, chord) {
			return false
		}
		for _, prev := range taken {
			if chordsOverlap(prev, chord) {
				return false
			}
		}
		return true
	}
	// claim takes the keys of spec that nothing earlier owns. An indexed
	// chord that only partly overlaps keeps its free digits, one by one.
	claim := func(spec string, skipPrefix bool) []string {
		chord, err := ParseChord(spec)
		if err != nil {
			return nil
		}
		if free(chord, skipPrefix) {
			taken = append(taken, chord)
			return []string{CanonicalChord(chord, spec)}
		}
		if !chord.Indexed {
			return nil
		}
		var keys []string
		for code := '1'; code <= '9'; code++ {
			digit := Chord{Key: chord.Key, Prefix: chord.Prefix}
			digit.Key.Code = code
			if free(digit, skipPrefix) {
				taken = append(taken, digit)
				keys = append(keys, CanonicalChord(digit, string(code)))
			}
		}
		return keys
	}
	// The space search is taken before the prefix and every other key
	// (the client opens it before it looks at the prefix).
	searchKeys := claimAll(c.WorkspaceSearchBindings(), func(spec string) []string { return claim(spec, true) })
	var commands []EffectiveCommand
	for _, binding := range c.Keys.Command {
		if keys := claim(binding.Key, false); len(keys) > 0 {
			commands = append(commands, EffectiveCommand{Key: strings.Join(keys, " "), Type: binding.Type, Description: binding.Description, Command: binding.Command})
		}
	}
	names := make([]string, 0, len(ActionDefaults))
	for name := range ActionDefaults {
		if name == "fullscreen" || name == "remote_image_paste" || name == "workspace_search" || strings.HasPrefix(name, "navigate_") {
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
	if len(searchKeys) > 0 {
		actions = append(actions, EffectiveAction{Action: "workspace_search", Keys: searchKeys})
	}
	for _, name := range names {
		keys := claimAll(c.ActionBindings(name), func(spec string) []string { return claim(spec, false) })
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

func claimAll(bindings Bindings, claim func(string) []string) []string {
	var keys []string
	for _, spec := range bindings {
		if spec != "" {
			keys = append(keys, claim(spec)...)
		}
	}
	return keys
}
