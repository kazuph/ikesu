package layout

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
)

var layoutFuzzSeeds = [][]byte{
	{0, 1, 0, 2, 1, 3},
	{0, 0, 0, 0, 0, 0, 0, 0, 10, 10, 10, 4, 4},
	{0, 1, 0, 1, 8, 2, 9, 3, 11, 0, 12, 1, 7, 7},
	{0, 3, 0, 5, 0, 7, 6, 1, 5, 0, 5, 1, 2, 0, 2, 1},
	{0, 0, 13, 0, 0, 1, 13, 1, 13, 2, 13, 3, 3, 0},
	{13, 0, 14, 0, 14, 1, 14, 2, 14, 3, 14, 4, 14, 5, 15, 0, 15, 8},
}

// FuzzLayoutOps applies byte-coded operation sequences to a live layout.
func FuzzLayoutOps(f *testing.F) {
	for _, seed := range layoutFuzzSeeds {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, script []byte) {
		if err := runLayoutScript(script); err != nil {
			t.Fatal(err)
		}
	})
}

// These numbers also identify operations in the Lean Oracle protocol.
const (
	opSplitAt = iota
	opClose
	opFocus
	opCycle
	opFocusDir
	opSwapLeaves
	opRotate
	opEqualize
	opMoveToSide
	opResizeDir
	opCyclePresets
	opSplitImplicit
	opRemoveLeaf
	opSplitFocused
	opSetRatioAt
	opSetOrder
	layoutOpCount
)

type layoutOp struct {
	kind, pane, other int // other is a fresh split ID or swap partner
	dir               Direction
	nav               NavDir
	flag              bool
	ratio             float64
	path              []bool
	order             []int
}

// The bool is the actual return value for bool methods. Void operations
// yield true to mark that the call completed.
func (o layoutOp) apply(l *Layout, area Rect) bool {
	switch o.kind {
	case opSplitAt:
		return l.SplitAt(o.pane, o.dir, o.other, o.ratio, o.flag)
	case opClose:
		return l.Close(o.pane)
	case opFocus:
		l.Focus(o.pane)
	case opCycle:
		l.Cycle(o.flag)
	case opFocusDir:
		l.FocusDir(o.nav, area)
	case opSwapLeaves:
		return l.SwapLeaves(o.pane, o.other)
	case opRotate:
		l.Rotate(o.flag)
	case opEqualize:
		l.Equalize()
	case opMoveToSide:
		return l.MoveToSide(o.pane, o.nav)
	case opResizeDir:
		return l.ResizeDir(o.pane, o.nav, o.ratio)
	case opCyclePresets:
		l.CyclePresets()
	case opSplitImplicit:
		return l.SplitImplicit(o.dir, o.other, o.ratio, o.flag)
	case opRemoveLeaf:
		return l.RemoveLeaf(o.pane)
	case opSplitFocused:
		l.SplitFocused(o.dir, o.other)
	case opSetRatioAt:
		return l.SetRatioAt(o.path, o.ratio)
	case opSetOrder:
		l.SetOrder(o.order)
	}
	return true
}

var edgeRatios = []float64{
	0.1, 0.5, 0.9, math.NaN(), math.Inf(1), math.Inf(-1), 0,
	1, -0.05, 0.05, math.Nextafter(0.1, 0), math.Nextafter(0.9, 1),
}

// Byte scripts attempt at most 64 new IDs, all starting at 2.
const missingPaneID = 1000

var fuzzLayoutArea = Rect{W: 120, H: 40}

// replayLayoutScript decodes two bytes per operation, with dynamic pane IDs
// selected in Go. The callback can retain the concrete operations for replay.
func replayLayoutScript(l *Layout, area Rect, script []byte, mixMissing bool, check func(layoutOp) error) error {
	next := 2
	for i := 0; i+1 < min(len(script), 128); i += 2 {
		kind, arg := int(script[i])%layoutOpCount, int(script[i+1])
		ids := l.PaneIDs()
		pick := ids[arg%len(ids)]
		op := layoutOp{kind: kind, pane: pick, dir: Direction(arg % 2), nav: NavDir(arg % 4), flag: arg%2 == 0}
		switch kind {
		case opSplitAt:
			op.other, op.ratio, op.flag = next, 0.1+float64(arg%9)/10, arg%3 == 0
			next++
		case opSwapLeaves:
			op.other = ids[(arg/2)%len(ids)]
		case opResizeDir:
			op.ratio = float64(arg%20) / 100
			if arg >= 128 {
				op.ratio = edgeRatios[arg%len(edgeRatios)]
			}
		case opSplitImplicit, opSplitFocused:
			op.other, op.ratio = next, 0.5
			next++
		case opRemoveLeaf:
			if len(ids) == 1 {
				// The sole pane can be detached by pane.move. That path
				// dissolves the tab and is outside the live layout invariant.
				op.kind = opClose
			}
		case opSetRatioAt:
			op.ratio = edgeRatios[arg%len(edgeRatios)]
			if arg >= 16 {
				for bits := arg >> 4; bits > 1; bits >>= 1 {
					op.path = append(op.path, bits&1 != 0)
				}
			}
		case opSetOrder:
			op.order = []int{pick, next + arg, pick}
			if arg%2 == 0 {
				slices.Reverse(ids)
				op.order = append(op.order, ids...)
			}
		}
		if mixMissing && script[i]&0x30 == 0x30 {
			switch op.kind {
			case opSplitAt, opClose, opFocus, opMoveToSide, opResizeDir, opRemoveLeaf:
				op.pane = missingPaneID
			case opSwapLeaves:
				if script[i]&0x40 == 0 {
					op.pane = missingPaneID
				} else {
					op.other = missingPaneID
				}
			}
		}
		op.apply(l, area)
		if err := check(op); err != nil {
			return fmt.Errorf("byte %d, operation %d, arg %d: %w", i, kind, arg, err)
		}
	}
	return nil
}

func runLayoutScript(script []byte) error {
	l := New(1)
	return replayLayoutScript(l, fuzzLayoutArea, script, false, func(_ layoutOp) error {
		return checkLayoutInvariants(l, fuzzLayoutArea)
	})
}

func checkLayoutInvariants(l *Layout, area Rect) error {
	if err := checkLayoutState(l); err != nil {
		return err
	}
	return checkLayoutTiles(l, area)
}

func checkLayoutState(l *Layout) error {
	if err := l.Validate(); err != nil {
		return err
	}
	seen := make(map[*Node]bool)
	var walk func(*Node) error
	walk = func(n *Node) error {
		if n == nil {
			return fmt.Errorf("layout contains a nil node")
		}
		if seen[n] {
			return fmt.Errorf("layout visits node %p twice", n)
		}
		seen[n] = true
		if n.Leaf >= 0 {
			if n.First != nil || n.Second != nil {
				return fmt.Errorf("leaf %d has children", n.Leaf)
			}
			return nil
		}
		if err := walk(n.First); err != nil {
			return err
		}
		return walk(n.Second)
	}
	if err := walk(l.Root()); err != nil {
		return err
	}
	leaves := l.LeafIDs()
	if len(leaves) == 0 {
		return fmt.Errorf("layout has no pane")
	}
	if l.PaneCount() != len(leaves) {
		return fmt.Errorf("PaneCount %d, leaves %v", l.PaneCount(), leaves)
	}
	sorted := slices.Clone(leaves)
	slices.Sort(sorted)
	if len(slices.Compact(slices.Clone(sorted))) != len(sorted) {
		return fmt.Errorf("duplicate pane id in tree %v", leaves)
	}
	ids := l.Order()
	slices.Sort(ids)
	if !slices.Equal(ids, sorted) {
		return fmt.Errorf("Order %v is not a permutation of leaves %v", l.Order(), leaves)
	}
	paneIDs := l.PaneIDs()
	slices.Sort(paneIDs)
	if !slices.Equal(paneIDs, sorted) {
		return fmt.Errorf("PaneIDs %v is not a permutation of leaves %v", l.PaneIDs(), leaves)
	}
	if !slices.Contains(leaves, l.Focused()) {
		return fmt.Errorf("focus %d is not a pane %v", l.Focused(), leaves)
	}
	return nil
}

func checkLayoutTiles(l *Layout, area Rect) error {
	panes := l.Panes(area)
	leaves := l.LeafIDs()
	if len(panes) != len(leaves) {
		return fmt.Errorf("Panes returned %d rects for %d panes", len(panes), len(leaves))
	}
	focused, cells := 0, 0
	for i, p := range panes {
		if p.ID != leaves[i] {
			return fmt.Errorf("pane %d at index %d, want leaf %d", p.ID, i, leaves[i])
		}
		r := p.Rect
		if r.W < 0 || r.H < 0 || r.X < area.X || r.Y < area.Y || r.X+r.W > area.X+area.W || r.Y+r.H > area.Y+area.H {
			return fmt.Errorf("pane %d rect %+v is outside %+v", p.ID, r, area)
		}
		if p.IsFocused {
			focused++
		}
		cells += r.W * r.H
		for _, q := range panes[i+1:] {
			if rectsOverlap(r, q.Rect) {
				return fmt.Errorf("panes %d %+v and %d %+v overlap", p.ID, r, q.ID, q.Rect)
			}
		}
	}
	if focused != 1 {
		return fmt.Errorf("%d panes are marked focused", focused)
	}
	if cells != area.W*area.H {
		return fmt.Errorf("panes cover %d cells, area has %d", cells, area.W*area.H)
	}
	return nil
}

func rectsOverlap(a, b Rect) bool {
	return a.W > 0 && a.H > 0 && b.W > 0 && b.H > 0 &&
		a.X < b.X+b.W && b.X < a.X+a.W && a.Y < b.Y+b.H && b.Y < a.Y+a.H
}

func TestLayoutInvariantRejectsAliasedNode(t *testing.T) {
	leaf := LeafNode(1)
	l := &Layout{root: SplitNode(Vertical, .5, leaf, leaf), focus: 1, order: []int{1}}
	if err := checkLayoutInvariants(l, fuzzLayoutArea); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Fatalf("want aliased-node error, got %v", err)
	}
}
