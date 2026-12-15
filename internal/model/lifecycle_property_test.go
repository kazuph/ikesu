package model

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/kazuph/ikesu/internal/layout"
)

// lifecyclePicker returns a choice in [0, n); ok is false when the source
// (fuzz bytes) is exhausted.
type lifecyclePicker func(n int) (int, bool)

func randPicker(r *rand.Rand) lifecyclePicker {
	return func(n int) (int, bool) { return r.IntN(n), true }
}

func bytesPicker(data []byte) lifecyclePicker {
	i := 0
	return func(n int) (int, bool) {
		if i >= len(data) {
			return 0, false
		}
		v := int(data[i])
		i++
		return v % n, true
	}
}

// statePanes lists every layout pane id (with multiplicity) of s.
func statePanes(s *AppState) []PaneID {
	var out []PaneID
	for _, ws := range s.Workspaces {
		for _, tab := range ws.Tabs {
			out = append(out, tab.Layout.PaneIDs()...)
		}
	}
	return out
}

// lifecycleCommand draws the next model command. Indices may be out of
// range and pane ids may be unknown on purpose.
func lifecycleCommand(s *AppState, pick lifecyclePicker) (Command, bool) {
	ok := true
	p := func(n int) int {
		if n <= 0 {
			return 0
		}
		v, more := pick(n)
		ok = ok && more
		return v
	}
	ws := func() int { return p(len(s.Workspaces) + 1) } // last value is out of range
	tab := func(wi int) int {
		if wi < 0 || wi >= len(s.Workspaces) {
			return p(2)
		}
		return p(len(s.Workspaces[wi].Tabs)+1) - 1 // -1 is out of range for most commands
	}
	pane := func() PaneID {
		ids := statePanes(s)
		if i := p(len(ids) + 1); i < len(ids) {
			return ids[i]
		}
		return 999
	}
	dir := func() layout.Direction { return layout.Direction(p(2)) }
	var cmd Command
	switch p(19) {
	case 0:
		cmd = CmdNewWorkspace{Cwd: "/w", NoFocus: p(2) == 1, InsertAfterActive: p(2) == 1}
	case 1:
		cmd = CmdCloseWorkspace{Index: ws()}
	case 2:
		cmd = CmdNewTab{Workspace: ws(), NoFocus: p(2) == 1}
	case 3:
		wi := ws()
		cmd = CmdCloseTab{Workspace: wi, Tab: tab(wi)}
	case 4:
		cmd = CmdSplitFocused{Dir: dir()}
	case 5:
		id := pane()
		wi, _ := s.FindPane(id)
		cmd = CmdSplitPane{Workspace: wi, Pane: id, Dir: dir(), Ratio: 0.5, Focus: p(2) == 1}
	case 6:
		cmd = CmdClosePane{Pane: pane()}
	case 7:
		cmd = CmdPaneExited{Pane: pane()}
	case 8:
		id := pane()
		dest := MoveDest{Kind: MoveDestKind(p(3)), Split: dir(), Ratio: 0.5}
		dest.TabW = ws()
		dest.TabT = tab(dest.TabW)
		dest.Workspace = ws() - 1
		cmd = CmdMovePane{Pane: id, Dest: dest, Focus: p(2) == 1}
	case 9:
		wi := ws()
		cmd = CmdApplyLayout{Workspace: wi, Tab: tab(wi), Root: lifecycleTree(p, 0), Focus: p(2) == 1}
	case 10:
		cmd = CmdSelectWorkspace{Index: ws()}
	case 11:
		wi := ws()
		cmd = CmdSelectTab{Workspace: wi, Tab: tab(wi)}
	case 12:
		wi := s.Active
		cmd = CmdMoveTab{Workspace: wi, Index: tab(wi), InsertIndex: tab(wi) + 1}
	case 13:
		wi := ws()
		cmd = CmdMoveTabToWorkspace{Workspace: wi, Index: tab(wi), Dest: ws(), Focus: p(2) == 1}
	case 14:
		cmd = CmdMoveWorkspace{Index: ws(), InsertIndex: ws()}
	case 15:
		cmd = CmdDuplicateWorkspace{Index: ws(), Focus: p(2) == 1}
	case 16:
		wi := ws()
		cmd = CmdSplitImplicit{Workspace: wi, Tab: tab(wi), Dir: dir(), Ratio: 0.5, Focus: p(2) == 1}
	case 17:
		cmd = CmdZoomPane{Pane: pane(), Mode: "toggle"}
	default:
		if p(8) == 0 {
			cmd = CmdQuit{}
		} else {
			cmd = CmdCyclePane{Next: p(2) == 1}
		}
	}
	return cmd, ok
}

// lifecycleTree draws an apply spec; a split may miss a child (unbuildable).
func lifecycleTree(p func(int) int, depth int) *ApplyNode {
	if depth >= 3 || p(3) == 0 {
		return &ApplyNode{Leaf: &ApplyLeaf{}}
	}
	n := &ApplyNode{Dir: layout.Direction(p(2)), Ratio: 0.5, First: lifecycleTree(p, depth+1)}
	if p(8) != 0 {
		n.Second = lifecycleTree(p, depth+1)
	}
	return n
}

// checkLifecycle verifies the invariants that must hold after any command.
func checkLifecycle(s *AppState, cmd Command, before []PaneID, effs []Effect) error {
	if _, quit := cmd.(CmdQuit); !quit {
		if _, ok := findEffect[EffQuit](effs); ok {
			return fmt.Errorf("%T emitted EffQuit", cmd)
		}
	}
	if len(s.Workspaces) == 0 {
		return fmt.Errorf("no workspace left")
	}
	if s.Active < 0 || s.Active >= len(s.Workspaces) {
		return fmt.Errorf("active workspace %d out of range %d", s.Active, len(s.Workspaces))
	}
	wsIDs := map[int]bool{}
	for wi, ws := range s.Workspaces {
		if wsIDs[ws.ID] {
			return fmt.Errorf("workspace id %d repeated", ws.ID)
		}
		wsIDs[ws.ID] = true
		if len(ws.Tabs) == 0 {
			return fmt.Errorf("workspace %d has no tab", wi)
		}
		if ws.ActiveTab < 0 || ws.ActiveTab >= len(ws.Tabs) {
			return fmt.Errorf("workspace %d active tab %d out of range %d", wi, ws.ActiveTab, len(ws.Tabs))
		}
		tabIDs := map[int]bool{}
		for ti, tab := range ws.Tabs {
			if tabIDs[tab.ID] {
				return fmt.Errorf("workspace %d repeats tab id %d", wi, tab.ID)
			}
			tabIDs[tab.ID] = true
			if err := tab.Layout.Validate(); err != nil {
				return fmt.Errorf("workspace %d tab %d: %w", wi, ti, err)
			}
		}
	}
	after := map[PaneID]bool{}
	for _, id := range statePanes(s) {
		if after[id] {
			return fmt.Errorf("pane %d appears twice", id)
		}
		after[id] = true
	}
	spawned, killed := map[PaneID]bool{}, map[PaneID]bool{}
	for _, e := range effs {
		switch e := e.(type) {
		case EffSpawnPane:
			spawned[e.Pane] = true
		case EffKillPane:
			killed[e.Pane] = true
		}
	}
	was := map[PaneID]bool{}
	for _, id := range before {
		was[id] = true
		if !after[id] && !killed[id] {
			return fmt.Errorf("pane %d left the layout without a kill (orphan process)", id)
		}
	}
	for id := range spawned {
		if !after[id] {
			return fmt.Errorf("spawned pane %d is not in any layout", id)
		}
	}
	for id := range after {
		if !was[id] && !spawned[id] {
			return fmt.Errorf("pane %d appeared without a spawn", id)
		}
		if killed[id] && !spawned[id] {
			return fmt.Errorf("killed pane %d is still in a layout", id)
		}
	}
	return nil
}

// runLifecycle applies up to steps drawn commands and reports the first
// broken invariant with the command history. With home set, a close that
// would remove the final workspace first adds a home workspace, as App.exec
// does; otherwise the model alone must refuse it.
func runLifecycle(pick lifecyclePicker, steps int) error {
	s := New("/tmp", 120, 40)
	var history []string
	for range steps {
		cmd, ok := lifecycleCommand(s, pick)
		if !ok {
			return nil
		}
		home, _ := pick(2)
		if home == 1 && s.ClosesLastWorkspace(cmd) {
			before := statePanes(s)
			effs := s.Apply(CmdNewWorkspace{Cwd: "/home", Name: "home"})
			history = append(history, "home")
			if err := checkLifecycle(s, CmdNewWorkspace{}, before, effs); err != nil {
				return fmt.Errorf("%w\nhistory: %v", err, history)
			}
		}
		before := statePanes(s)
		effs := s.Apply(cmd)
		history = append(history, fmt.Sprintf("%#v", cmd))
		if err := checkLifecycle(s, cmd, before, effs); err != nil {
			return fmt.Errorf("%w\nhistory: %v", err, history)
		}
		if _, quit := cmd.(CmdQuit); quit {
			return nil
		}
	}
	return nil
}

// Random sequences of create/close/split/move/apply/exit commands keep the
// lifecycle invariants after every step: at least one workspace, every
// workspace has a tab, every layout validates, pane ids are unique, the
// selection is in range, panes leave only by a kill (no orphan process),
// and only CmdQuit quits.
func TestLifecycleInvariantsHoldForRandomCommands(t *testing.T) {
	t.Parallel()
	for seed := range uint64(400) {
		if err := runLifecycle(randPicker(rand.New(rand.NewPCG(seed, 0x1fe))), 150); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
	}
}

// FuzzLifecycleInvariants drives the same generator from fuzz bytes.
func FuzzLifecycleInvariants(f *testing.F) {
	f.Add([]byte{})
	f.Add([]byte{6, 0, 0, 0})                         // close the only pane
	f.Add([]byte{3, 0, 0, 0})                         // close the only tab
	f.Add([]byte{9, 0, 1, 1, 0, 0})                   // replace the only tab
	f.Add([]byte{0, 0, 0, 8, 0, 2, 0, 0, 0, 0, 0, 0}) // new space, move pane
	f.Fuzz(func(t *testing.T, data []byte) {
		if err := runLifecycle(bytesPicker(data), 64); err != nil {
			t.Fatal(err)
		}
	})
}
