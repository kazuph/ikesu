package config

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	uv "github.com/charmbracelet/ultraviolet"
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
		"toggle_sidebar_visible":       {"shift+cmd+["},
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

// A key the user turned off stays off, also after the config crossed to
// the display client as JSON (the snapshot).
func TestDesktopKeysKeepExplicitUnbind(t *testing.T) {
	t.Parallel()
	c, err := Decode([]byte("[keys]\nprefix = \"ctrl+t\"\nzoom_focus_cycle = \"\"\nnext_workspace = []\ntoggle_sidebar = \"prefix+b\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var crossed Config
	if err := json.Unmarshal(data, &crossed); err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []Config{c, crossed} {
		actions, _ := cfg.WithDesktopKeys().EffectiveKeys()
		got := actionKeys(actions)
		for _, name := range []string{"zoom_focus_cycle", "next_workspace"} {
			if keys, ok := got[name]; ok {
				t.Errorf("%s was turned off but has %v", name, keys)
			}
		}
		if want := []string{"prefix+b"}; !reflect.DeepEqual(got["toggle_sidebar"], want) {
			t.Errorf("toggle_sidebar = %v, want only %v", got["toggle_sidebar"], want)
		}
		if want := []string{"cmd+j"}; reflect.DeepEqual(got["previous_workspace"], want) {
			t.Errorf("previous_workspace took next's key")
		}
	}
}

// A digit the user gave to something else leaves the other eight to
// switch_workspace.
func TestDesktopKeysKeepFreeDigits(t *testing.T) {
	t.Parallel()
	got := desktopKeys(t, "[keys]\nprefix = \"ctrl+t\"\nnew_tab = \"cmd+3\"\n")
	keys := got["switch_workspace"]
	if len(keys) != 8 || slices.Contains(keys, "cmd+3") || !slices.Contains(keys, "cmd+1") || !slices.Contains(keys, "cmd+9") {
		t.Fatalf("switch_workspace = %v, want cmd+1..9 without cmd+3", keys)
	}
}

func TestDesktopBracketShiftDistinctAndSearchRespectsClaimedPrefixSlash(t *testing.T) {
	t.Parallel()
	// Disabling cmd+[ must not let cmd+shift+[ match plain cmd+[.
	ch, err := ParseChord("cmd+shift+[")
	if err != nil {
		t.Fatal(err)
	}
	if ch.Match(uv.Key{Code: '[', Mod: uv.ModSuper}, false) {
		t.Fatal("cmd+shift+[ matched plain cmd+[")
	}
	if !ch.Match(uv.Key{Code: '[', Mod: uv.ModSuper | uv.ModShift}, false) {
		t.Fatal("cmd+shift+[ did not match cmd+shift+[")
	}

	// Claiming prefix+/ for new_tab keeps prefix+/ on new_tab while workspace_search gets cmd+f.
	got := desktopKeys(t, "[keys]\nnew_tab = \"prefix+/\"\n")
	if !slices.Contains(got["new_tab"], "prefix+/") {
		t.Fatalf("new_tab = %v, want prefix+/", got["new_tab"])
	}
	if slices.Contains(got["workspace_search"], "prefix+/") {
		t.Fatalf("workspace_search reclaimed prefix+/: %v", got["workspace_search"])
	}
	if !slices.Contains(got["workspace_search"], "cmd+f") {
		t.Fatalf("workspace_search = %v, want cmd+f", got["workspace_search"])
	}
}
