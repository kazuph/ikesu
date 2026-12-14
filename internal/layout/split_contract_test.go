package layout

import (
	"fmt"
	"strings"
	"testing"

	"github.com/kazuph/ikesu/internal/assure/contract"
)

func TestSplitRequiresFreshNonnegativeID(t *testing.T) {
	if !contract.On {
		t.Skip("ikesu_contracts is disabled")
	}
	for _, tc := range []struct {
		name string
		call func(*Layout, int)
	}{
		{"SplitAt", func(l *Layout, id int) { l.SplitAt(1, Vertical, id, .5, false) }},
		{"SplitImplicit", func(l *Layout, id int) { l.SplitImplicit(Vertical, id, .5, false) }},
		{"SplitFocused", func(l *Layout, id int) { l.SplitFocused(Vertical, id) }},
	} {
		for _, id := range []int{-1, 1} {
			t.Run(fmt.Sprintf("%s/%d", tc.name, id), func(t *testing.T) {
				l := New(1)
				defer func() {
					msg, ok := recover().(string)
					if !ok || !strings.Contains(msg, "split requires a fresh nonnegative pane ID") {
						t.Fatalf("expected the split precondition, got %q", msg)
					}
					if l.PaneCount() != 1 || l.Focused() != 1 {
						t.Fatal("precondition failure changed the layout")
					}
				}()
				tc.call(l, id)
			})
		}
	}
}
