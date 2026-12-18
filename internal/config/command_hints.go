package config

import (
	"strings"
	"unicode"

	uv "github.com/charmbracelet/ultraviolet"
)

// InlineHintActions are the actions whose ⌘ keys ikesu draws in place (on
// the space cards and headings) while ⌘ is held. `ikesu config keys --json`
// reports them as inline_hints, so Ikesu.app knows this ikesu draws them
// and leaves them out of its cheat sheet.
var InlineHintActions = []string{"switch_workspace", "next_workspace", "previous_workspace"}

// CommandHintKeys are the labels of the ⌘ keys drawn in place while ⌘ is
// held. Only keys typed with ⌘ (Super) and without the prefix count: the
// hints show only while ⌘ is down.
type CommandHintKeys struct {
	// Digits[i] is the key for the (i+1)-th space ("⌘1"), "" for none.
	Digits         [9]string
	Next, Previous string
}

// Any reports whether there is a hint to draw.
func (k CommandHintKeys) Any() bool {
	return k.Next != "" || k.Previous != "" || k.Digits != [9]string{}
}

// CommandHintKeys reads the keys in effect (EffectiveKeys) for the actions
// in InlineHintActions.
func (c Config) CommandHintKeys() CommandHintKeys {
	actions, _ := c.EffectiveKeys()
	var out CommandHintKeys
	for _, a := range actions {
		for _, spec := range a.Keys {
			chord, err := ParseChord(spec)
			if err != nil || chord.Prefix || !chord.Key.Mod.Contains(uv.ModSuper) {
				continue
			}
			switch a.Action {
			case "switch_workspace":
				for d := '1'; d <= '9'; d++ {
					if (chord.Indexed || chord.Key.Code == d) && out.Digits[d-'1'] == "" {
						out.Digits[d-'1'] = CommandHintLabel(chord.Key.Mod, d)
					}
				}
			case "next_workspace":
				if out.Next == "" {
					out.Next = CommandHintLabel(chord.Key.Mod, chord.Key.Code)
				}
			case "previous_workspace":
				if out.Previous == "" {
					out.Previous = CommandHintLabel(chord.Key.Mod, chord.Key.Code)
				}
			}
		}
	}
	return out
}

// CommandHintLabel writes a ⌘ key as the Mac menus do: ⌃⌥⇧⌘ then the key.
func CommandHintLabel(mod uv.KeyMod, code rune) string {
	names := map[rune]string{uv.KeyUp: "↑", uv.KeyDown: "↓", uv.KeyLeft: "←", uv.KeyRight: "→", uv.KeyEnter: "↩", uv.KeyTab: "⇥", ' ': "Space"}
	key, ok := names[code]
	if !ok {
		if !unicode.IsPrint(code) || code >= uv.KeyExtended {
			return ""
		}
		key = strings.ToUpper(string(code))
	}
	var b strings.Builder
	for _, m := range []struct {
		mod  uv.KeyMod
		mark string
	}{{uv.ModCtrl, "⌃"}, {uv.ModAlt, "⌥"}, {uv.ModShift, "⇧"}} {
		if mod.Contains(m.mod) {
			b.WriteString(m.mark)
		}
	}
	return b.String() + "⌘" + key
}
