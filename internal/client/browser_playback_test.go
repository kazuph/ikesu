package client

import (
	"maps"
	"os"
	"path/filepath"
	"testing"
)

func TestBrowserPlaybackFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "playing")
	if got := browserPlayback(path); len(got) != 0 {
		t.Fatal(got)
	}
	for data, want := range map[string]map[int]bool{
		`["s12","s5","s5","s0","s9::t2","s-1","other"]`: {12: true, 5: true},
		`[]`: nil, `invalid`: nil,
	} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if got := browserPlayback(path); !maps.Equal(got, want) {
			t.Fatalf("%s: got %v, want %v", data, got, want)
		}
	}
}
