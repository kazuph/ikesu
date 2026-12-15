package config

import (
	"bytes"
	"reflect"
	"sort"
	"testing"

	"github.com/BurntSushi/toml"
)

// FuzzConfigDecode checks that Decode never panics, that its warnings are
// sorted, and that an accepted config survives the save path: settings saves
// decode the file into a generic table and re-encode it (writeConfigValues),
// so decoding that re-encoded table must give the same Config.
func FuzzConfigDecode(f *testing.F) {
	for _, seed := range []string{
		"",
		"config_version = 2\n",
		"[ui]\nkoi = true\nsidebar_width = 30\n[ui.toast]\ndelivery = \"ikesu\"\n",
		"[keys]\nsplit_vertical = [\"ctrl+t v\", \"\"]\nquit = \"bad chord!!\"\n",
		"[theme]\nname = 12\n[ui.sound]\nenabled = \"yes\"\n",
		"[guard]\nmode = \"\"\n[agent]\nshell = \"/bin/zsh\"\n[agent.env]\nA = \"1\"\n",
		"[experimental]\nallow_nested = true\nunknown = [1, 2]\n",
		"onboarding = false\n[[plugins.keys]]\nkey = \"x\"\n",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<16 {
			return
		}
		c, err := Decode(data)
		if err != nil {
			return
		}
		if !sort.StringsAreSorted(c.Warnings) {
			t.Fatalf("warnings are not sorted: %q", c.Warnings)
		}
		var table map[string]any
		if _, err := toml.Decode(string(data), &table); err != nil {
			t.Fatalf("Decode accepted input the generic decoder rejects: %v", err)
		}
		var encoded bytes.Buffer
		if err := toml.NewEncoder(&encoded).Encode(table); err != nil {
			// The save path reports this error instead of writing.
			return
		}
		again, err := Decode(encoded.Bytes())
		if err != nil {
			t.Fatalf("re-encoded config was rejected: %v\n%s", err, encoded.Bytes())
		}
		if !reflect.DeepEqual(c, again) {
			t.Fatalf("config changed through the save path\ninput: %q\nencoded: %q\nbefore: %+v\nafter:  %+v", data, encoded.Bytes(), c, again)
		}
	})
}
