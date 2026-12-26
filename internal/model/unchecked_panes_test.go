package model

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/kazuph/ikesu/internal/layout"
)

// The next server must know them too: the state is handed over as JSON.
func TestPaneNumberedWithoutReservationsIsMarked(t *testing.T) {
	var err error
	s := NewWithPaneReservations("/", 80, 24, func() (map[PaneID]bool, error) { return nil, err })
	err = errors.New("closed")
	s.Apply(CmdSplitFocused{Dir: layout.Vertical})
	err = nil
	s.Apply(CmdSplitFocused{Dir: layout.Vertical})
	data, marshalErr := json.Marshal(s)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	var next AppState
	if err := json.Unmarshal(data, &next); err != nil {
		t.Fatal(err)
	}
	if len(next.UncheckedPanes) != 1 || next.UncheckedPanes[2].IsZero() {
		t.Fatalf("marked %v, not only pane 2", next.UncheckedPanes)
	}
}
