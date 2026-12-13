package layout

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/assure/proof"
)

type tokens []string

func (ts *tokens) ints(values ...int) {
	for _, n := range values {
		*ts = append(*ts, strconv.Itoa(n))
	}
}

func (ts *tokens) ratio(r float64) { *ts = append(*ts, strconv.FormatUint(math.Float64bits(r), 10)) }

func (ts *tokens) flag(b bool) {
	if b {
		ts.ints(1)
	} else {
		ts.ints(0)
	}
}

func (ts *tokens) list(ids []int) {
	ts.ints(len(ids))
	ts.ints(ids...)
}

func (ts *tokens) rect(r Rect) { ts.ints(r.X, r.Y, r.W, r.H) }

func (ts *tokens) tree(n *Node, canonical bool) {
	if n.Leaf >= 0 {
		ts.ints(0, n.Leaf)
		return
	}
	ts.ints(1, int(n.Direction))
	r := n.Ratio
	if canonical && math.IsNaN(r) {
		// Lean normalizes NaN payloads when reading Float bits.
		r = math.Float64frombits(0x7ff8000000000000)
	}
	ts.ratio(r)
	ts.tree(n.First, canonical)
	ts.tree(n.Second, canonical)
}

func (o layoutOp) encode(ts *tokens) {
	ts.ints(o.kind)
	switch o.kind {
	case opSplitAt:
		ts.ints(o.pane, int(o.dir), o.other)
		ts.ratio(o.ratio)
		ts.flag(o.flag)
	case opClose, opFocus, opRemoveLeaf:
		ts.ints(o.pane)
	case opCycle, opRotate:
		ts.flag(o.flag)
	case opFocusDir:
		ts.ints(int(o.nav))
	case opSwapLeaves:
		ts.ints(o.pane, o.other)
	case opMoveToSide, opResizeDir:
		ts.ints(o.pane, int(o.nav))
		if o.kind == opResizeDir {
			ts.ratio(o.ratio)
		}
	case opSplitImplicit:
		ts.ints(int(o.dir), o.other)
		ts.ratio(o.ratio)
		ts.flag(o.flag)
	case opSplitFocused:
		ts.ints(int(o.dir), o.other)
	case opSetRatioAt:
		ts.ints(len(o.path))
		for _, p := range o.path {
			ts.flag(p)
		}
		ts.ratio(o.ratio)
	case opSetOrder:
		ts.list(o.order)
	}
}

func stateTokens(l *Layout) tokens {
	var ts tokens
	ts.ints(l.Focused())
	ts.list(l.Order())
	ts.tree(l.Root(), true)
	return ts
}

// The count of containing panes is constant between consecutive rectangle
// edges. Sample the first in-bounds cell in each such region.
func tileCoversEveryCell(panes []PaneRect, area Rect) bool {
	if area.W == 0 || area.H == 0 {
		return true
	}
	xs, ys := []int{area.X}, []int{area.Y}
	for _, p := range panes {
		xs = append(xs, p.Rect.X, p.Rect.X+p.Rect.W)
		ys = append(ys, p.Rect.Y, p.Rect.Y+p.Rect.H)
	}
	slices.Sort(xs)
	slices.Sort(ys)
	xs, ys = slices.Compact(xs), slices.Compact(ys)
	for _, x := range xs {
		if x < area.X || x >= area.X+area.W {
			continue
		}
		for _, y := range ys {
			if y < area.Y || y >= area.Y+area.H {
				continue
			}
			count := 0
			for _, p := range panes {
				if p.Rect.Contains(x, y) {
					count++
				}
			}
			if count != 1 {
				return false
			}
		}
	}
	return true
}

func stateLine(l *Layout, area Rect, ok bool) (string, error) {
	wf := checkLayoutState(l)
	if wf != nil {
		return "", wf
	}
	if err := checkLayoutTiles(l, area); err != nil {
		return "", err
	}
	panes := l.Panes(area)
	tile := tileCoversEveryCell(panes, area)
	if !tile {
		return "", fmt.Errorf("expected exactly one containing pane per cell: area=%+v panes=%+v", area, panes)
	}
	var ts tokens
	ts.flag(ok)
	ts.flag(wf == nil)
	ts.flag(tile)
	ts = append(ts, stateTokens(l)...)
	ts.ints(len(panes))
	for _, p := range panes {
		ts.ints(p.ID)
		ts.rect(p.Rect)
		ts.flag(p.IsFocused)
	}
	return strings.Join(ts, " "), nil
}

type leanOracle struct {
	stdin io.WriteCloser
	out   *bufio.Reader
	lines int
}

func compareOracleLine(got, want string) error {
	if got != want+"\n" {
		return fmt.Errorf("Go   %s\nLean %s", want, got)
	}
	return nil
}

func (o *leanOracle) match(want string) error {
	line, err := o.out.ReadString('\n')
	if err != nil {
		return err
	}
	if err := compareOracleLine(line, want); err != nil {
		return err
	}
	o.lines++
	return nil
}

type layoutCase struct {
	area  Rect
	id    int
	root  *Node // nil selects New. Otherwise select Restore.
	gob   bool  // Initialize Go through a valid GobEncode/GobDecode round trip.
	focus int
	order []int
	ops   []layoutOp
}

func (c layoutCase) start() (*Layout, error) {
	if c.root == nil {
		return New(c.id), nil
	}
	if !c.gob {
		return Restore(cloneNode(c.root), c.focus, c.order), nil
	}
	original := &Layout{root: c.root, focus: c.focus, order: c.order}
	raw, err := original.GobEncode()
	if err != nil {
		return nil, err
	}
	decoded := new(Layout)
	return decoded, decoded.GobDecode(raw)
}

func (o *leanOracle) check(c layoutCase) error {
	var ts tokens
	ts.rect(c.area)
	if c.root == nil {
		ts.ints(0, c.id)
	} else {
		ts.ints(1, c.focus)
		ts.list(c.order)
		ts.tree(c.root, false)
	}
	ts.ints(len(c.ops))
	for _, op := range c.ops {
		op.encode(&ts)
	}
	input := strings.Join(ts, " ")
	if _, err := fmt.Fprintln(o.stdin, input); err != nil {
		return err
	}
	l, err := c.start()
	if err != nil {
		return err
	}
	check := func(ok bool) error {
		want, err := stateLine(l, c.area, ok)
		if err != nil {
			return err
		}
		return o.match(want)
	}
	if err := check(true); err != nil {
		return fmt.Errorf("initial: %w\ninput: %s", err, input)
	}
	for i, op := range c.ops {
		if err := check(op.apply(l, c.area)); err != nil {
			return fmt.Errorf("step %d (operation %d): %w\ninput: %s", i+1, op.kind, err, input)
		}
	}
	return nil
}

func scriptCase(area Rect, script []byte, mixMissing bool) (layoutCase, error) {
	c := layoutCase{area: area, id: 1}
	err := replayLayoutScript(New(c.id), area, script, mixMissing, func(op layoutOp) error {
		c.ops = append(c.ops, op)
		return nil
	})
	return c, err
}

func layoutSpecCases() []layoutCase {
	three := chain(Vertical, []int{1, 2, 3})
	// The low-order bit is lost if an int is rounded through Float64 first.
	const float32Tie = 1<<54 + 1<<30 + 1
	cases := []layoutCase{
		{area: Rect{W: 90, H: 30}, root: SplitNode(Vertical, .5, LeafNode(1), LeafNode(3)),
			focus: 1, order: []int{1, 3}, ops: []layoutOp{
				{kind: opSplitAt, pane: 2, other: 9, ratio: .5, flag: true},
				{kind: opClose, pane: 2}, {kind: opFocus, pane: 2},
				{kind: opSwapLeaves, pane: 2, other: 1}, {kind: opSwapLeaves, pane: 3, other: 2},
				{kind: opMoveToSide, pane: 2, nav: NavLeft},
				{kind: opResizeDir, pane: 2, nav: NavRight, ratio: .05},
				{kind: opRemoveLeaf, pane: 2},
			}},
		{area: Rect{W: float32Tie, H: 1}, id: 1, ops: []layoutOp{{kind: opSplitFocused, other: 2}}},
	}
	for _, side := range []NavDir{NavLeft, NavUp, NavDown} {
		cases = append(cases, layoutCase{area: Rect{W: 90, H: 30}, root: three,
			focus: 2, order: []int{1, 2, 3}, ops: []layoutOp{
				{kind: opSetRatioAt, ratio: .5}, {kind: opMoveToSide, pane: 2, nav: side},
			}})
	}
	cases = append(cases, layoutCase{area: Rect{W: 90, H: 30}, root: three,
		focus: 2, order: []int{1, 2, 3}, ops: []layoutOp{
			{kind: opSetRatioAt, ratio: .8},
			{kind: opSetRatioAt, path: []bool{true}, ratio: .8}, {kind: opEqualize},
		}})
	nine := []int{1, 4, 5, 6, 7, 8, 9, 10, 11}
	presets := layoutCase{area: Rect{W: 180, H: 45}, root: chain(Vertical, nine),
		focus: 7, order: nine}
	for range 7 {
		presets.ops = append(presets.ops, layoutOp{kind: opCyclePresets})
	}
	cases = append(cases, presets)
	implicitIDs := []int{1, 4, 5}
	implicit := layoutCase{area: Rect{W: 90, H: 30}, root: chain(Vertical, implicitIDs),
		focus: 1, order: implicitIDs, ops: []layoutOp{
			{kind: opRotate, flag: true},
			{kind: opSplitImplicit, other: 6, ratio: .5},
			{kind: opSplitImplicit, dir: Horizontal, other: 7, ratio: .5},
			{kind: opSplitAt, pane: 1, other: 8, ratio: .5},
			{kind: opCyclePresets},
		}}
	cases = append(cases, implicit)
	reloaded := Restore(cloneNode(implicit.root), implicit.focus, implicit.order)
	for _, op := range implicit.ops {
		op.apply(reloaded, implicit.area)
	}
	cases = append(cases, layoutCase{area: implicit.area, root: reloaded.Root(),
		focus: reloaded.Focused(), order: reloaded.Order(), gob: true})
	cases = append(cases, layoutCase{area: implicit.area, root: reloaded.Root(), focus: 999,
		order: []int{999, 8, 8, 1}})

	for _, dir := range []Direction{Vertical, Horizontal} {
		cases = append(cases, layoutCase{area: Rect{W: 90, H: 30}, id: 1, ops: []layoutOp{
			{kind: opSplitFocused, other: 2}, {kind: opSplitFocused, dir: dir, other: 3},
			{kind: opFocus, pane: 2}, {kind: opRotate, flag: true}, {kind: opRotate},
			{kind: opClose, pane: 2}, {kind: opClose, pane: 3},
		}})
		clamp := layoutCase{area: Rect{W: 90, H: 30}, id: 1,
			ops: []layoutOp{{kind: opSplitFocused, dir: dir, other: 2}}}
		for _, ratio := range []float64{-1, 0, .1, .5, .9, 1, 2, math.NaN(), math.Inf(-1), math.Inf(1)} {
			clamp.ops = append(clamp.ops, layoutOp{kind: opSetRatioAt, ratio: ratio})
		}
		cases = append(cases, clamp)
	}
	for _, ratio := range []float64{.5, .8} {
		c := layoutCase{area: Rect{W: 90, H: 30}, root: SplitNode(Vertical, ratio, LeafNode(5), LeafNode(1)),
			focus: 1, order: []int{5, 1}}
		for range 4 {
			c.ops = append(c.ops, layoutOp{kind: opCyclePresets})
		}
		cases = append(cases, c)
	}
	// A valid raw gob may contain ratios that did not go through SplitNode.
	// These values exercise the checked conversion itself on both sides.
	for _, r := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), math.Ldexp(1, 63), 1.5, -.5} {
		cases = append(cases, layoutCase{area: Rect{X: -3, Y: -2, W: 7, H: 1},
			root:  &Node{Leaf: -1, Ratio: r, First: LeafNode(1), Second: LeafNode(2)},
			focus: 1, order: []int{1, 2}, gob: true})
	}
	return cases
}

type layoutPath struct {
	l   *Layout
	ops []layoutOp
}

const exhaustiveLayoutTransitions = 2846

func exhaustLayout(t *testing.T, oracle *leanOracle) {
	const startID = 1
	area := Rect{X: -1, Y: 2, W: 17, H: 7}
	proof.Exhaust(t, proof.Bound{
		Name: "lean-layout-operations", Claim: "Go and Lean agree after each reachable bounded transition",
		Depth: 4, Domain: map[string]string{"initial": "New(1)", "operations": "one concrete input per admissible operation per state"},
		WantCases: exhaustiveLayoutTransitions,
		WantPerAction: map[string]uint64{
			"0": 178, "1": 178, "2": 178, "3": 178, "4": 178, "5": 178, "6": 178, "7": 178,
			"8": 178, "9": 178, "10": 178, "11": 178, "12": 176, "13": 178, "14": 178, "15": 178,
		},
	}, proof.System[layoutPath, layoutOp]{
		Init: func() []layoutPath { return []layoutPath{{l: New(startID)}} },
		Actions: func(s layoutPath) []layoutOp {
			ids := s.l.Order()
			next := slices.Max(ids) + 1
			first, last := ids[0], ids[len(ids)-1]
			ops := []layoutOp{
				{kind: opSplitAt, pane: first, other: next, ratio: .1, flag: true},
				{kind: opClose, pane: last}, {kind: opFocus, pane: first},
				{kind: opCycle, flag: true}, {kind: opFocusDir, nav: NavRight},
				{kind: opSwapLeaves, pane: first, other: last}, {kind: opRotate, flag: true},
				{kind: opEqualize}, {kind: opMoveToSide, pane: first, nav: NavUp},
				{kind: opResizeDir, pane: last, nav: NavRight, ratio: .05},
				{kind: opCyclePresets}, {kind: opSplitImplicit, dir: Horizontal, other: next, ratio: .9},
				{kind: opSplitFocused, dir: Horizontal, other: next},
				{kind: opSetRatioAt, ratio: .9}, {kind: opSetOrder, order: []int{last, first}},
			}
			if len(ids) > 1 {
				ops = append(ops, layoutOp{kind: opRemoveLeaf, pane: first})
			}
			return ops
		},
		Name: func(o layoutOp) string { return strconv.Itoa(o.kind) },
		Step: func(s layoutPath, o layoutOp) layoutPath {
			o.apply(s.l, area)
			s.ops = append(s.ops, o)
			return s
		},
		Key: func(s layoutPath) string { return strings.Join(stateTokens(s.l), " ") },
		Inv: func(s layoutPath) error {
			return oracle.check(layoutCase{area: area, id: startID, ops: s.ops})
		},
	})
}

func TestLeanLayoutDifferential(t *testing.T) {
	binary := leanOraclePath
	if binary == "" {
		if leanOracleRequired {
			t.Fatal("IKESU_LEAN_ORACLE is required")
		}
		t.Skip("IKESU_LEAN_ORACLE is unset")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary)
	cmd.Stderr = os.Stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	defer func() {
		if !waited {
			cancel()
			_ = cmd.Wait()
		}
	}()
	oracle := leanOracle{stdin: input, out: bufio.NewReader(output)}
	var handshake tokens
	for _, ratio := range []float64{0.1, 0.9, 0.5, 0.05} {
		handshake.ratio(ratio)
	}
	if err := oracle.match(strings.Join(handshake, " ")); err != nil {
		t.Fatalf("Float handshake: %v", err)
	}
	t.Logf("Float bit handshake: %s", strings.Join(handshake, " "))
	start := oracle.lines
	for i, seed := range layoutFuzzSeeds {
		c, err := scriptCase(fuzzLayoutArea, seed, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := oracle.check(c); err != nil {
			t.Fatalf("fuzz seed %d: %v", i, err)
		}
	}
	for i, c := range layoutSpecCases() {
		if err := oracle.check(c); err != nil {
			t.Fatalf("spec example %d: %v", i, err)
		}
	}
	fixtures := oracle.lines - start
	t.Logf("fixtures: %d lines", fixtures)
	start = oracle.lines
	exhaustLayout(t, &oracle)
	exhaustive := oracle.lines - start
	t.Logf("exhaustive: %d lines (%d transitions)", exhaustive, exhaustiveLayoutTransitions)

	const randomCases, randomOps = 2000, 64
	rng := rand.New(rand.NewPCG(0x1ce5, 0xcafe))
	dimensions := []int{0, 1, 2, 7, 65, 65535}
	var missing [layoutOpCount]int
	start = oracle.lines
	for i := range randomCases {
		area := Rect{X: rng.IntN(65536) - 32768, Y: rng.IntN(65536) - 32768,
			W: dimensions[i%len(dimensions)], H: dimensions[(i/len(dimensions))%len(dimensions)]}
		var script [2 * randomOps]byte
		for j := range script {
			script[j] = byte(rng.Uint32N(256))
		}
		c, err := scriptCase(area, script[:], true)
		if err != nil {
			t.Fatal(err)
		}
		for _, op := range c.ops {
			if op.pane == missingPaneID || op.kind == opSwapLeaves && op.other == missingPaneID {
				missing[op.kind]++
			}
		}
		if err := oracle.check(c); err != nil {
			t.Fatalf("random case %d: %v", i, err)
		}
	}
	for _, kind := range []int{opSplitAt, opClose, opFocus, opSwapLeaves, opMoveToSide, opResizeDir, opRemoveLeaf} {
		if missing[kind] == 0 {
			t.Fatalf("random inputs omitted a missing ID for operation %d", kind)
		}
	}
	t.Logf("random missing IDs: SplitAt=%d Close=%d Focus=%d SwapLeaves=%d MoveToSide=%d ResizeDir=%d RemoveLeaf=%d",
		missing[opSplitAt], missing[opClose], missing[opFocus], missing[opSwapLeaves],
		missing[opMoveToSide], missing[opResizeDir], missing[opRemoveLeaf])
	random := oracle.lines - start
	const wantFixtures, wantExhaustive = 142, 13723
	if fixtures != wantFixtures || exhaustive != wantExhaustive || random != randomCases*(1+randomOps) {
		t.Fatalf("coverage differs: fixtures=%d exhaustive=%d random=%d", fixtures, exhaustive, random)
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	if extra, err := oracle.out.ReadString('\n'); err != io.EOF || extra != "" {
		t.Fatalf("unexpected oracle output after corpus: %q (%v)", extra, err)
	}
	err = cmd.Wait()
	waited = true
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Lean layout matched: handshake=1 fixtures=%d exhaustive=%d random=%d total=%d",
		fixtures, exhaustive, random, oracle.lines)
}

func TestLeanLayoutComparisonRejectsDifferentExpectedLine(t *testing.T) {
	if err := compareOracleLine("1 0 1\n", "1 0 1"); err != nil {
		t.Fatal(err)
	}
	if err := compareOracleLine("1 0 1\n", "1 1 1"); err == nil {
		t.Fatal("comparison accepted a different expected line")
	}
}

func TestTileCoverageChecksCells(t *testing.T) {
	area := Rect{X: -2, Y: 3, W: 3, H: 1}
	start := PaneRect{ID: 1, Rect: Rect{X: -2, Y: 3, W: 2, H: 1}}
	for _, tc := range []struct {
		name  string
		tailX int
		want  bool
	}{
		{"partition", 0, true},
		{"equal total area with overlap and hole", -1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tail := PaneRect{ID: 2, Rect: Rect{X: tc.tailX, Y: 3, W: 1, H: 1}}
			if got := tileCoversEveryCell([]PaneRect{start, tail}, area); got != tc.want {
				t.Errorf("cell coverage = %v, want %v", got, tc.want)
			}
		})
	}
	if !tileCoversEveryCell(nil, Rect{W: 0, H: 65535}) {
		t.Fatal("an empty area has no uncovered cells")
	}
}
