package config

import (
	"reflect"
	"testing"
)

func desktopKeys(t *testing.T, toml string) map[string][]string {
	t.Helper()
	c, err := Decode([]byte(toml))
	if err != nil {
		t.Fatal(err)
	}
	actions, _ := c.WithDesktopKeys().EffectiveKeys()
	return actionKeys(actions)
}

// Inside Ikesu.app the actions nobody assigned get ⌘ keys; the defaults
// they already had stay.
func TestDesktopKeysFillUnassignedActions(t *testing.T) {
	t.Parallel()
	got := desktopKeys(t, "[keys]\nprefix = \"ctrl+t\"\n")
	for name, want := range map[string][]string{
		"switch_workspace":             {"cmd+1..9"},
		"next_workspace":               {"cmd+j"},
		"previous_workspace":           {"cmd+k"},
		"focus_history_back":           {"cmd+["},
		"focus_history_forward":        {"cmd+]"},
		"workspace_search":             {"cmd+f", "prefix+/"},
		"zoom_focus_cycle":             {"cmd+z"},
		"toggle_sidebar":               {"shift+cmd+[", "prefix+b"},
		"toggle_right_sidebar_visible": {"shift+cmd+]"},
	} {
		if !reflect.DeepEqual(got[name], want) {
			t.Errorf("%s = %v, want %v", name, got[name], want)
		}
	}
}

// The user's keys win: an action they set keeps only theirs, and a default
// whose ⌘ key they gave to something else is left out.
func TestDesktopKeysYieldToTheUser(t *testing.T) {
	t.Parallel()
	got := desktopKeys(t, `
[keys]
prefix = "ctrl+t"
next_workspace = "ctrl+j"
new_tab = "cmd+z"
focus_history_back = "cmd+left"
[[keys.command]]
key = "cmd+k"
type = "shell"
command = "true"
`)
	if want := []string{"ctrl+j"}; !reflect.DeepEqual(got["next_workspace"], want) {
		t.Errorf("next_workspace = %v, want only the user's %v", got["next_workspace"], want)
	}
	if want := []string{"cmd+z"}; !reflect.DeepEqual(got["new_tab"], want) {
		t.Errorf("new_tab = %v, want %v", got["new_tab"], want)
	}
	if keys, ok := got["zoom_focus_cycle"]; ok {
		t.Errorf("zoom_focus_cycle took the user's cmd+z: %v", keys)
	}
	if keys, ok := got["previous_workspace"]; ok {
		t.Errorf("previous_workspace took the command's cmd+k: %v", keys)
	}
	if want := []string{"cmd+left"}; !reflect.DeepEqual(got["focus_history_back"], want) {
		t.Errorf("focus_history_back = %v, want %v", got["focus_history_back"], want)
	}
	if want := []string{"cmd+]"}; !reflect.DeepEqual(got["focus_history_forward"], want) {
		t.Errorf("focus_history_forward = %v, want %v", got["focus_history_forward"], want)
	}
}

// Outside Ikesu.app nothing changes.
func TestNoDesktopKeysWithoutTheApp(t *testing.T) {
	c, err := Decode([]byte("[keys]\nprefix = \"ctrl+t\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	actions, _ := c.EffectiveKeys()
	if keys := actionKeys(actions)["zoom_focus_cycle"]; len(keys) != 0 {
		t.Errorf("zoom_focus_cycle has keys outside the app: %v", keys)
	}
	t.Setenv(DesktopAppEnv, "")
	if DesktopApp() {
		t.Error("DesktopApp without the variable")
	}
	t.Setenv(DesktopAppEnv, "1")
	if !DesktopApp() {
		t.Error("DesktopApp with the variable")
	}
}
