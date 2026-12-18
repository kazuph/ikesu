package config

import "testing"

// Only ⌘ keys typed without the prefix become in-place hints; every one of
// an action is kept, with Hyper and named keys written out.
func TestCommandHintKeys(t *testing.T) {
	t.Parallel()
	all := [9]string{"⌘1", "⌘2", "⌘3", "⌘4", "⌘5", "⌘6", "⌘7", "⌘8", "⌘9"}
	for _, tc := range []struct {
		name, toml string
		digits     [9]string
		next, prev string
	}{
		{"cmd", "[keys]\nswitch_workspace='cmd+1..9'\nnext_workspace='cmd+j'\nprevious_workspace='cmd+k'\n", all, "⌘J", "⌘K"},
		{"not cmd", "[keys]\nswitch_workspace='ctrl+1..9'\nnext_workspace='prefix+j'\nprevious_workspace='alt+k'\n", [9]string{}, "", ""},
		{"defaults", "", [9]string{}, "", ""},
		{"shift", "[keys]\nnext_workspace='cmd+shift+down'\n", [9]string{}, "⇧⌘↓", ""},
		{"hyper and f-keys", "[keys]\nnext_workspace='cmd+hyper+j'\nprevious_workspace='cmd+f1'\n", [9]string{}, "Hyper+⌘J", "⌘F1"},
		{"several", "[keys]\nnext_workspace=['cmd+j','cmd+down']\nswitch_workspace=['cmd+1..9','cmd+shift+1']\n",
			[9]string{"⌘1 ⇧⌘1", "⌘2", "⌘3", "⌘4", "⌘5", "⌘6", "⌘7", "⌘8", "⌘9"}, "⌘J ⌘↓", ""},
	} {
		c, err := Decode([]byte(tc.toml))
		if err != nil {
			t.Fatal(tc.name, err)
		}
		got := c.CommandHintKeys()
		var digits [9]string
		for i, d := range got.Digits {
			digits[i] = JoinHints(d, nil)
		}
		if digits != tc.digits || JoinHints(got.Next, nil) != tc.next || JoinHints(got.Previous, nil) != tc.prev {
			t.Errorf("%s: digits %q next %q prev %q", tc.name, digits, JoinHints(got.Next, nil), JoinHints(got.Previous, nil))
		}
		if got.Any() != (tc.next != "" || tc.prev != "" || tc.digits != [9]string{}) {
			t.Errorf("%s: Any = %v", tc.name, got.Any())
		}
	}
}
