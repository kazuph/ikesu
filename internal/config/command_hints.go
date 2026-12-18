package config

import (
	"strings"
	"unicode"

	uv "github.com/charmbracelet/ultraviolet"
)

// InlineHintActions are the actions whose ⌘ keys ikesu draws in place (on
// the space cards and headings) while ⌘ is held. `ikesu config keys --json`
// reports them as inline_hints, so Ikesu.app knows this ikesu draws them.
var InlineHintActions = []string{"switch_workspace", "next_workspace", "previous_workspace"}

// CommandHint is one ⌘ key to draw: its label and the key it stands for.
type CommandHint struct {
	Label string
	Key   uv.Key
}

// CommandHintKeys are the ⌘ keys drawn in place while ⌘ is held. Only keys
// typed with ⌘ (Super) and without the prefix count: the hints show only
// while ⌘ is down. Every such key of an action is kept, in config order.
type CommandHintKeys struct {
	// Digits[i] are the keys for the (i+1)-th space ("⌘1").
	Digits         [9][]CommandHint
	Next, Previous []CommandHint
}

// Any reports whether there is a hint to draw.
func (k CommandHintKeys) Any() bool {
	if len(k.Next) > 0 || len(k.Previous) > 0 {
		return true
	}
	for _, d := range k.Digits {
		if len(d) > 0 {
			return true
		}
	}
	return false
}

// JoinHints writes the labels of the hints keep accepts (all with nil),
// space separated.
func JoinHints(hints []CommandHint, keep func(uv.Key) bool) string {
	var labels []string
	for _, h := range hints {
		if keep == nil || keep(h.Key) {
			labels = append(labels, h.Label)
		}
	}
	return strings.Join(labels, " ")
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
					if chord.Indexed || chord.Key.Code == d {
						key := chord.Key
						key.Code = d
						out.Digits[d-'1'] = append(out.Digits[d-'1'], CommandHint{Label: CommandHintLabel(key), Key: key})
					}
				}
			case "next_workspace":
				out.Next = append(out.Next, CommandHint{Label: CommandHintLabel(chord.Key), Key: chord.Key})
			case "previous_workspace":
				out.Previous = append(out.Previous, CommandHint{Label: CommandHintLabel(chord.Key), Key: chord.Key})
			}
		}
	}
	return out
}

// CommandHintLabel writes a ⌘ key as the Mac menus do: ⌃⌥⇧⌘ then the key.
// Hyper, which has no Mac symbol, is written out. A key without a symbol is
// written by name (F1, Pgup, ...).
func CommandHintLabel(k uv.Key) string {
	names := map[rune]string{uv.KeyUp: "↑", uv.KeyDown: "↓", uv.KeyLeft: "←", uv.KeyRight: "→", uv.KeyEnter: "↩", uv.KeyTab: "⇥", uv.KeyBackspace: "⌫", uv.KeyEscape: "⎋", ' ': "Space"}
	key, ok := names[k.Code]
	if !ok {
		if unicode.IsPrint(k.Code) && k.Code < uv.KeyExtended {
			key = strings.ToUpper(string(k.Code))
		} else {
			name := uv.Key{Code: k.Code}.String()
			if name == "" {
				name = "?"
			}
			key = strings.ToUpper(name[:1]) + name[1:]
		}
	}
	var b strings.Builder
	if k.Mod.Contains(uv.ModHyper) {
		b.WriteString("Hyper+")
	}
	for _, m := range []struct {
		mod  uv.KeyMod
		mark string
	}{{uv.ModCtrl, "⌃"}, {uv.ModAlt, "⌥"}, {uv.ModShift, "⇧"}} {
		if k.Mod.Contains(m.mod) {
			b.WriteString(m.mark)
		}
	}
	return b.String() + "⌘" + key
}
