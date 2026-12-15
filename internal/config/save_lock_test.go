package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/BurntSushi/toml"
)

// Regression for C5: settings saves read, change and rewrite config.toml with
// no lock, so two concurrent saves (two clients) could drop one change.
func TestConcurrentSettingsSavesKeepEveryChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("config_version = 2\n[custom]\nkeep = \"me\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvVar, path)
	const writers = 24
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	start := make(chan struct{})
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			errs <- SaveSidebarSetting(fmt.Sprintf("lock_test_%02d", i), "set")
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var saved map[string]any
	if _, err := toml.DecodeFile(path, &saved); err != nil {
		t.Fatal(err)
	}
	ui, _ := saved["ui"].(map[string]any)
	missing := 0
	for i := 0; i < writers; i++ {
		if ui[fmt.Sprintf("lock_test_%02d", i)] != "set" {
			missing++
		}
	}
	if missing != 0 {
		t.Fatalf("%d of %d concurrent saves were lost: %v", missing, writers, ui)
	}
	if custom, _ := saved["custom"].(map[string]any); custom["keep"] != "me" {
		t.Fatalf("unknown setting was lost: %v", saved)
	}
}
