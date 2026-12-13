// Package proof runs bounded exhaustive checks (有界全数検査).
// Outside the declared bounds, behavior is unchecked by this package
// (未検査、fuzz の証拠のみ).
package proof

import (
	"slices"
	"testing"
)

// Bound declares the checked domain and expected coverage. Declare it with
// constant literals in a *_spec_test.go file so the trust ledger can read it.
type Bound struct {
	Name, Claim string
	Depth       int
	Domain      map[string]string
	WantCases   uint64
	WantAssumed uint64
}

// System describes the initial states and transitions to check. Step must call
// production code. Callbacks must preserve the inputs for other branches;
// copy mutable state before changing it.
type System[S, A any] struct {
	Init    func() []S
	Actions func(S) []A
	Step    func(S, A) (next S, ok bool) // false excludes this transition by assumption.
	Key     func(S) string               // Optional. Equal keys must have equivalent future transitions.
	Inv     func(S) error
}

// Result counts enqueued states (unique when Key is set), attempted
// transitions, and transitions excluded by assumption.
type Result struct{ States, Transitions, Assumed uint64 }

// Exhaust checks all paths up to Depth in breadth-first order. The invariant
// is checked on every initial state and every successful transition, even when
// the resulting state has already been enqueued.
func Exhaust[S, A any](t testing.TB, b Bound, sys System[S, A]) Result {
	t.Helper()
	type node struct {
		state  S
		parent *node
		action A
	}
	var result Result
	var nextDepth []*node
	seen := make(map[string]struct{})
	enqueue := func(n *node) {
		t.Helper()
		if err := sys.Inv(n.state); err != nil {
			var trace []A
			initial := n
			for initial.parent != nil {
				trace = append(trace, initial.action)
				initial = initial.parent
			}
			slices.Reverse(trace)
			t.Fatalf("%s: initial state %+v, actions %v: %v", b.Name, initial.state, trace, err)
		}
		if sys.Key != nil {
			key := sys.Key(n.state)
			if _, exists := seen[key]; exists {
				return
			}
			seen[key] = struct{}{}
		}
		result.States++
		nextDepth = append(nextDepth, n)
	}
	for _, state := range sys.Init() {
		enqueue(&node{state: state})
	}
	for depth := 0; depth < b.Depth; depth++ {
		currentDepth := nextDepth
		nextDepth = nil
		for _, n := range currentDepth {
			for _, action := range sys.Actions(n.state) {
				result.Transitions++
				state, ok := sys.Step(n.state, action)
				if !ok {
					result.Assumed++
					continue
				}
				enqueue(&node{state: state, parent: n, action: action})
			}
		}
	}
	switch {
	case result.Transitions == 0:
		t.Fatalf("%s: vacuous check: no transitions", b.Name)
	case result.Transitions == result.Assumed:
		t.Fatalf("%s: vacuous check: all %d transitions excluded", b.Name, result.Transitions)
	case result.Transitions != b.WantCases || result.Assumed != b.WantAssumed:
		t.Fatalf("%s: transitions=%d (want %d), assumed=%d (want %d)", b.Name, result.Transitions, b.WantCases, result.Assumed, b.WantAssumed)
	}
	return result
}
