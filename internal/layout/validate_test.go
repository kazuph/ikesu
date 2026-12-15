package layout

import (
	"bytes"
	"encoding/gob"
	"errors"
	"math"
	"testing"
)

func encodeWire(t testing.TB, w layoutWire) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(w); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func split(dir Direction, ratio float64, a, b *Node) *Node {
	return &Node{Leaf: -1, Direction: dir, Ratio: ratio, First: a, Second: b}
}

func TestValidateTreeRejectsMalformedTrees(t *testing.T) {
	shared := LeafNode(2)
	loop := split(Vertical, .5, LeafNode(1), nil)
	loop.Second = loop
	deep := LeafNode(0)
	for i := 1; i <= MaxPanes; i++ {
		deep = split(Horizontal, .5, deep, LeafNode(i))
	}
	for name, root := range map[string]*Node{
		"nil root":         nil,
		"nil first":        split(Vertical, .5, nil, LeafNode(1)),
		"nil second":       split(Vertical, .5, LeafNode(1), nil),
		"leaf children":    {Leaf: 1, First: LeafNode(2), Second: LeafNode(3)},
		"marker -2":        {Leaf: -2, First: LeafNode(1), Second: LeafNode(2)},
		"duplicate id":     split(Vertical, .5, LeafNode(1), LeafNode(1)),
		"shared subtree":   split(Vertical, .5, shared, split(Horizontal, .5, LeafNode(3), shared)),
		"cycle":            loop,
		"direction 2":      split(Direction(2), .5, LeafNode(1), LeafNode(2)),
		"direction -1":     split(Direction(-1), .5, LeafNode(1), LeafNode(2)),
		"NaN ratio":        split(Vertical, math.NaN(), LeafNode(1), LeafNode(2)),
		"+Inf ratio":       split(Vertical, math.Inf(1), LeafNode(1), LeafNode(2)),
		"-Inf ratio":       split(Vertical, math.Inf(-1), LeafNode(1), LeafNode(2)),
		"ratio 0":          split(Vertical, 0, LeafNode(1), LeafNode(2)),
		"ratio 0.0999":     split(Vertical, 0.0999, LeafNode(1), LeafNode(2)),
		"ratio 0.9001":     split(Vertical, 0.9001, LeafNode(1), LeafNode(2)),
		"more than limit":  deep,
		"negative in pair": split(Vertical, .5, LeafNode(1), &Node{Leaf: -7}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := ValidateTree(root); !errors.Is(err, ErrInvalidLayout) {
				t.Fatalf("ValidateTree = %v, want ErrInvalidLayout", err)
			}
		})
	}
}

func TestValidateTreeAcceptsBoundaries(t *testing.T) {
	full := LeafNode(0)
	for i := 1; i < MaxPanes; i++ {
		full = split(Horizontal, .5, full, LeafNode(i))
	}
	for name, root := range map[string]*Node{
		"single leaf 0": LeafNode(0),
		"ratio 0.1":     split(Vertical, .1, LeafNode(1), LeafNode(2)),
		"ratio 0.9":     split(Horizontal, .9, LeafNode(1), LeafNode(2)),
		"MaxPanes":      full,
	} {
		if err := ValidateTree(root); err != nil {
			t.Errorf("%s: ValidateTree = %v", name, err)
		}
	}
}

func TestLayoutValidateFocusAndOrder(t *testing.T) {
	root := split(Vertical, .5, LeafNode(1), LeafNode(2))
	for name, l := range map[string]*Layout{
		"nil layout":      nil,
		"focus missing":   {root: root, focus: 3, order: []int{1, 2}},
		"order short":     {root: root, focus: 1, order: []int{1}},
		"order duplicate": {root: root, focus: 1, order: []int{1, 1}},
		"order foreign":   {root: root, focus: 1, order: []int{1, 3}},
		"order long":      {root: root, focus: 1, order: []int{1, 2, 2}},
	} {
		if err := l.Validate(); !errors.Is(err, ErrInvalidLayout) {
			t.Errorf("%s: Validate = %v, want ErrInvalidLayout", name, err)
		}
	}
	if err := (&Layout{root: root, focus: 2, order: []int{2, 1}}).Validate(); err != nil {
		t.Fatalf("valid layout rejected: %v", err)
	}
}

// GobDecode rejects a structurally broken tree and leaves the receiver
// exactly as it was.
func TestGobDecodeRejectsBrokenTreesAndKeepsReceiver(t *testing.T) {
	for name, w := range map[string]layoutWire{
		"nil child":    {Root: split(Vertical, .5, LeafNode(1), nil), Focus: 1, Order: []int{1}},
		"duplicate id": {Root: split(Vertical, .5, LeafNode(1), LeafNode(1)), Focus: 1, Order: []int{1}},
		"marker -3":    {Root: &Node{Leaf: -3, First: LeafNode(1), Second: LeafNode(2)}, Focus: 1, Order: []int{1, 2}},
		"direction 5":  {Root: split(Direction(5), .5, LeafNode(1), LeafNode(2)), Focus: 1, Order: []int{1, 2}},
		"no root":      {Focus: 1, Order: []int{1}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := New(5)
			l.SplitFocused(Horizontal, 6)
			before := l.Fingerprint()
			if err := l.GobDecode(encodeWire(t, w)); !errors.Is(err, ErrInvalidLayout) {
				t.Fatalf("GobDecode = %v, want ErrInvalidLayout", err)
			}
			if got := l.Fingerprint(); got != before || l.Validate() != nil {
				t.Fatalf("receiver changed to %s (want %s)", got, before)
			}
		})
	}
}

// GobDecode repairs what an older or stale sender can produce: ratios are
// clamped as SplitNode does, focus and order are repaired as Restore does.
func TestGobDecodeRepairsRatioFocusAndOrder(t *testing.T) {
	for name, tc := range map[string]struct {
		w         layoutWire
		ratio     float64
		focus     int
		wantOrder []int
	}{
		"NaN ratio":     {layoutWire{split(Vertical, math.NaN(), LeafNode(1), LeafNode(2)), 1, []int{1, 2}}, .5, 1, []int{1, 2}},
		"ratio 1.5":     {layoutWire{split(Vertical, 1.5, LeafNode(1), LeafNode(2)), 2, []int{2, 1}}, .9, 2, []int{2, 1}},
		"ratio -Inf":    {layoutWire{split(Horizontal, math.Inf(-1), LeafNode(1), LeafNode(2)), 1, []int{1, 2}}, .1, 1, []int{1, 2}},
		"focus missing": {layoutWire{split(Vertical, .3, LeafNode(1), LeafNode(2)), 9, []int{1, 2}}, .3, 1, []int{1, 2}},
		"order stale":   {layoutWire{split(Vertical, .3, LeafNode(1), LeafNode(2)), 2, []int{2, 2, 7}}, .3, 2, []int{2, 1}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var l Layout
			if err := l.GobDecode(encodeWire(t, tc.w)); err != nil {
				t.Fatal(err)
			}
			if err := l.Validate(); err != nil {
				t.Fatal(err)
			}
			if l.Root().Ratio != tc.ratio || l.Focused() != tc.focus || !equalInts(l.Order(), tc.wantOrder) {
				t.Fatalf("ratio %v focus %d order %v, want %v %d %v", l.Root().Ratio, l.Focused(), l.Order(), tc.ratio, tc.focus, tc.wantOrder)
			}
		})
	}
}

func TestGobRoundTripAfterOperations(t *testing.T) {
	l := New(1)
	l.SplitFocused(Vertical, 2)
	l.SplitFocused(Horizontal, 3)
	l.SetRatioAt([]bool{true}, 0.3)
	l.Rotate(true)
	data, err := l.GobEncode()
	if err != nil {
		t.Fatal(err)
	}
	var got Layout
	if err := got.GobDecode(data); err != nil {
		t.Fatal(err)
	}
	if got.Fingerprint() != l.Fingerprint() || !equalInts(got.Order(), l.Order()) {
		t.Fatalf("round trip %s %v, want %s %v", got.Fingerprint(), got.Order(), l.Fingerprint(), l.Order())
	}
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestRestoreCheckedRejectsAndRepairs(t *testing.T) {
	if _, err := RestoreChecked(split(Vertical, .5, LeafNode(1), LeafNode(1)), 1, nil); !errors.Is(err, ErrInvalidLayout) {
		t.Fatalf("duplicate tree accepted: %v", err)
	}
	l, err := RestoreChecked(split(Vertical, .5, LeafNode(1), LeafNode(2)), 9, []int{2, 2, 7})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Validate(); err != nil {
		t.Fatalf("repaired layout invalid: %v", err)
	}
	if l.Focused() != 1 || !equalInts(l.Order(), []int{2, 1}) {
		t.Fatalf("focus %d order %v, want 1 [2 1]", l.Focused(), l.Order())
	}
}

func TestCloneTreeSharesNothing(t *testing.T) {
	root := split(Vertical, .5, LeafNode(1), split(Horizontal, .4, LeafNode(2), LeafNode(3)))
	c := CloneTree(root)
	if err := ValidateTree(split(Vertical, .5, root, c)); err == nil {
		// Leaf ids repeat, so this must fail; the point is that it fails on
		// ids, not on shared nodes.
		t.Fatal("expected duplicate ids")
	}
	c.Second.Ratio = .7
	if root.Second.Ratio != .4 {
		t.Fatal("clone aliases the original")
	}
}

// FuzzLayoutGobDecode feeds arbitrary bytes to GobDecode. Whatever is
// accepted must satisfy Validate, survive every operation with the
// invariants intact, and re-encode to the same state.
func FuzzLayoutGobDecode(f *testing.F) {
	l := New(1)
	l.SplitFocused(Vertical, 2)
	l.SplitFocused(Horizontal, 3)
	good, _ := l.GobEncode()
	f.Add(good)
	f.Add(encodeWire(f, layoutWire{Root: split(Vertical, math.NaN(), LeafNode(1), LeafNode(2)), Focus: 1, Order: []int{1, 2}}))
	f.Add(encodeWire(f, layoutWire{Root: split(Vertical, .5, LeafNode(1), nil), Focus: 1, Order: []int{1}}))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		var got Layout
		if err := got.GobDecode(data); err != nil {
			return
		}
		if err := got.Validate(); err != nil {
			t.Fatalf("accepted invalid layout: %v", err)
		}
		if err := checkLayoutInvariants(&got, fuzzLayoutArea); err != nil {
			t.Fatalf("accepted layout breaks invariants: %v", err)
		}
		again, err := got.GobEncode()
		if err != nil {
			t.Fatal(err)
		}
		var back Layout
		if err := back.GobDecode(again); err != nil || back.Fingerprint() != got.Fingerprint() {
			t.Fatalf("re-decode %v %s want %s", err, back.Fingerprint(), got.Fingerprint())
		}
		ids := got.LeafIDs()
		fresh := 0
		for _, id := range ids {
			fresh = max(fresh, id+1)
		}
		if fresh > 0 { // max id + 1 overflows only for id == MaxInt
			got.SplitFocused(Vertical, fresh)
		}
		got.Close(ids[0])
		got.Rotate(true)
		got.CyclePresets()
		if err := checkLayoutInvariants(&got, fuzzLayoutArea); err != nil {
			t.Fatalf("operations on decoded layout break invariants: %v", err)
		}
	})
}

// In the normal build a split with a used or negative pane id is refused,
// so no caller bug can create duplicate leaves (contract builds panic).
func TestSplitRefusesUsedOrNegativeID(t *testing.T) {
	for _, id := range []int{1, 2, -1} {
		l := New(1)
		l.SplitFocused(Vertical, 2)
		before := l.Fingerprint()
		func() {
			defer func() { _ = recover() }() // contract builds panic instead
			if l.SplitAt(1, Horizontal, id, .5, true) || l.SplitImplicit(Horizontal, id, .5, true) {
				t.Errorf("split with id %d accepted", id)
			}
		}()
		if l.Fingerprint() != before || l.Validate() != nil {
			t.Errorf("split with id %d changed the layout to %s", id, l.Fingerprint())
		}
	}
}

// Fingerprint drives layout_updated events; a ratio change smaller than the
// old four-decimal rounding must still change it.
func TestFingerprintSeesSmallRatioChanges(t *testing.T) {
	l := New(1)
	l.SplitFocused(Vertical, 2)
	before := l.Fingerprint()
	l.SetRatioAt(nil, 0.50001)
	if l.Fingerprint() == before {
		t.Fatalf("fingerprint %s unchanged after a ratio change", before)
	}
}
