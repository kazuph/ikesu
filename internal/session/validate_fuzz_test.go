package session

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/layout"
)

// FuzzValidateYieldsRestorableLayouts checks the contract between session
// restore and the layout package: whatever JSON is accepted, Validate leaves
// a file whose every tab restores to a layout satisfying layout.Validate,
// with positive pane ids unique across the whole file and exactly one pane
// record per leaf. A second Validate is a no-op, and the JSON
// round trip used by Save/Load preserves it.
func FuzzValidateYieldsRestorableLayouts(f *testing.F) {
	for _, seed := range []string{
		`{"version":1,"workspaces":[{"id":1,"tabs":[{"id":1,"focused":1,"order":[1],"layout":{"leaf":1},"panes":[{"id":1}]}]}]}`,
		`{"version":1,"workspaces":[{"id":1,"tabs":[{"id":1,"focused":9,"order":[2,2,7],"layout":{"leaf":-1,"direction":"v","ratio":0.5,"first":{"leaf":1},"second":{"leaf":1}},"panes":[{"id":1},{"id":1}]}]}]}`,
		`{"version":1,"workspaces":[{"id":1,"tabs":[{"id":1,"layout":{"leaf":-1,"direction":"x","first":{"leaf":1},"second":{"leaf":2}}}]}]}`,
		`{"version":1,"workspaces":[{"id":1,"tabs":[{"id":1,"zoomed":5,"layout":{"leaf":-1,"direction":"h","ratio":1e308,"first":{"leaf":0},"second":{"leaf":-5,"direction":"v","first":{"leaf":3},"second":{"leaf":4}}}}]},{"id":1,"tabs":[]}]}`,
		`{"version":1,"active":-3,"workspaces":[{"id":2,"active_tab":7,"tabs":[{"id":1,"focused":2,"order":[2],"layout":{"leaf":2},"panes":[{"id":2}]}]},{"id":2,"tabs":[{"id":1,"focused":2,"order":[2],"layout":{"leaf":2},"panes":[{"id":2}]}]}]}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		stop := watchdog(data)
		defer stop()
		var file File
		if json.Unmarshal(data, &file) != nil {
			return
		}
		file.Validate()
		checkRestorable(t, &file)
		once, _ := json.Marshal(file)
		if w := file.Validate(); len(w) != 0 {
			t.Fatalf("second Validate warned %v", w)
		}
		twice, _ := json.Marshal(file)
		if string(once) != string(twice) {
			t.Fatalf("Validate is not idempotent:\n%s\n%s", once, twice)
		}
		// Save writes json.MarshalIndent of the file and Load unmarshals it;
		// the disk part (fsync, rename) is covered by the Save tests and
		// kept out of the fuzz loop because fsync dominates its cost.
		var back File
		if err := json.Unmarshal(twice, &back); err != nil {
			t.Fatal(err)
		}
		if normalize(&back) != string(twice) {
			t.Fatal("JSON round trip changed the validated file")
		}
	})
}

func normalize(f *File) string {
	b, _ := json.Marshal(f)
	return string(b)
}

func checkRestorable(t *testing.T, f *File) {
	t.Helper()
	if len(f.Workspaces) > 0 && (f.Active < 0 || f.Active >= len(f.Workspaces)) {
		t.Fatalf("active workspace %d of %d", f.Active, len(f.Workspaces))
	}
	seen := map[int]bool{}
	for _, w := range f.Workspaces {
		if len(w.Tabs) == 0 || w.ActiveTab < 0 || w.ActiveTab >= len(w.Tabs) {
			t.Fatalf("workspace %d: %d tabs, active %d", w.ID, len(w.Tabs), w.ActiveTab)
		}
		for _, tab := range w.Tabs {
			l, err := layout.RestoreChecked(ToLayoutNode(tab.Layout), tab.Focused, tab.Order)
			if err != nil {
				t.Fatalf("tab %d does not restore: %v", tab.ID, err)
			}
			if err := l.Validate(); err != nil {
				t.Fatalf("tab %d restores to an invalid layout: %v", tab.ID, err)
			}
			if l.Focused() != tab.Focused || !reflect.DeepEqual(l.Order(), tab.Order) {
				t.Fatalf("tab %d: restore repaired focus/order (%d %v → %d %v) that Validate should have fixed", tab.ID, tab.Focused, tab.Order, l.Focused(), l.Order())
			}
			leaves := l.LeafIDs()
			if len(tab.Panes) != len(leaves) {
				t.Fatalf("tab %d: %d records for %d leaves", tab.ID, len(tab.Panes), len(leaves))
			}
			for i, p := range tab.Panes {
				if p.ID <= 0 || seen[p.ID] || p.ID != leaves[i] {
					t.Fatalf("tab %d: pane record %d (leaf %d) is not a fresh positive id", tab.ID, p.ID, leaves[i])
				}
				seen[p.ID] = true
			}
			if tab.Zoomed != 0 && !containsInt(leaves, tab.Zoomed) {
				t.Fatalf("tab %d zooms missing pane %d", tab.ID, tab.Zoomed)
			}
		}
	}
}

func containsInt(s []int, v int) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// watchdog panics (crashing the fuzz worker, so the input is saved as a
// failure) when one input takes longer than two seconds.
func watchdog(data []byte) func() {
	done := make(chan struct{})
	go func() {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			panic(fmt.Sprintf("input took over 2s: %q", data))
		}
	}()
	return func() { close(done) }
}
