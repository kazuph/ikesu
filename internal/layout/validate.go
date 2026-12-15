package layout

import (
	"errors"
	"fmt"
	"math"
)

// MaxPanes bounds the number of leaves a tree that arrives from outside the
// process (display transport, live handoff, saved sessions) may hold, so a
// corrupt or hostile payload cannot make the recursive tree helpers walk an
// unbounded tree. The operations do not enforce it: every pane owns a PTY,
// and the process runs out of descriptors long before 65536 panes
// (docs/formal/ASSUMPTIONS.md).
const MaxPanes = 1 << 16

// ErrInvalidLayout is wrapped by every error Validate and ValidateTree return.
var ErrInvalidLayout = errors.New("invalid layout")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidLayout, fmt.Sprintf(format, args...))
}

// ValidateTree checks the structural invariants of a BSP tree, in the normal
// build as well as under contracts:
//
//   - the root exists, and every split has exactly two non-nil children;
//   - a leaf has a nonnegative pane id and no children; a split is marked
//     with Leaf == -1 (other negative values are rejected);
//   - Direction is Vertical or Horizontal, Ratio is finite and in [0.1, 0.9];
//   - no node is reachable twice (no shared subtree, no cycle);
//   - pane ids are unique and there are at most MaxPanes of them.
//
// It walks the tree iteratively, so even a degenerate input cannot overflow
// the stack before being rejected.
func ValidateTree(root *Node) error { return validateTree(root, false) }

// validateTree is ValidateTree; with repairRatio it clamps a split ratio
// into [0.1, 0.9] (NaN becomes 0.5, as SplitNode does) instead of rejecting
// it. Structural defects are rejected either way.
func validateTree(root *Node, repairRatio bool) error {
	if root == nil {
		return invalid("nil root")
	}
	seenNode := make(map[*Node]bool)
	seenID := make(map[int]bool)
	stack := []*Node{root}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if n == nil {
			return invalid("split has a nil child")
		}
		if seenNode[n] {
			return invalid("node %p is reachable twice (shared subtree or cycle)", n)
		}
		seenNode[n] = true
		if len(seenNode) > 2*MaxPanes-1 {
			return invalid("more than %d panes", MaxPanes)
		}
		switch {
		case n.Leaf >= 0:
			if n.First != nil || n.Second != nil {
				return invalid("leaf %d has children", n.Leaf)
			}
			if seenID[n.Leaf] {
				return invalid("pane %d appears twice", n.Leaf)
			}
			seenID[n.Leaf] = true
		case n.Leaf == -1:
			if n.Direction != Vertical && n.Direction != Horizontal {
				return invalid("split direction %d", n.Direction)
			}
			if repairRatio {
				n.Ratio = clampRatio(n.Ratio)
			}
			if math.IsNaN(n.Ratio) || n.Ratio < 0.1 || n.Ratio > 0.9 {
				return invalid("split ratio %v outside [0.1, 0.9]", n.Ratio)
			}
			stack = append(stack, n.Second, n.First)
		default:
			return invalid("node marker %d is neither a pane id nor -1", n.Leaf)
		}
	}
	return nil
}

// Validate checks the whole layout: the tree (see ValidateTree), that the
// focused pane is a leaf, and that the creation order is a permutation of
// the leaves. Every operation of this package keeps these invariants; the
// check exists for values built outside the package's operations.
func (l *Layout) Validate() error {
	if l == nil {
		return invalid("nil layout")
	}
	if err := ValidateTree(l.root); err != nil {
		return err
	}
	ids := collectIDs(l.root)
	if !containsID(ids, l.focus) {
		return invalid("focus %d is not a pane", l.focus)
	}
	if len(l.order) != len(ids) {
		return invalid("order has %d ids for %d panes", len(l.order), len(ids))
	}
	seen := make(map[int]bool, len(ids))
	for _, id := range l.order {
		if seen[id] || !containsID(ids, id) {
			return invalid("order %v is not a permutation of panes %v", l.order, ids)
		}
		seen[id] = true
	}
	return nil
}

// CloneTree returns a deep copy of n, so that the result shares no node with
// the input. Restore takes ownership of its root; callers that keep using a
// tree they pass in must clone it first.
func CloneTree(n *Node) *Node { return cloneNode(n) }

// RestoreChecked is Restore for trees that come from outside the process: it
// rejects a structurally invalid tree instead of adopting it, then repairs a
// stale focus and order exactly as Restore does.
func RestoreChecked(root *Node, focused int, order []int) (*Layout, error) {
	if err := ValidateTree(root); err != nil {
		return nil, err
	}
	return Restore(root, focused, order), nil
}

// decodeRepair adopts a tree decoded from another process. It rejects
// structural defects and repairs what an older or slightly stale sender can
// legitimately produce: a ratio outside [0.1, 0.9] is clamped as SplitNode
// would, and focus and order are repaired as Restore does. The result
// always satisfies Validate.
func decodeRepair(root *Node, focused int, order []int) (*Layout, error) {
	if err := validateTree(root, true); err != nil {
		return nil, err
	}
	l := Restore(root, focused, order)
	if err := l.Validate(); err != nil {
		return nil, err // unreachable: Restore repairs focus and order
	}
	return l, nil
}
