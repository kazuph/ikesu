// Package proof runs bounded exhaustive checks (有界全数検査).
// Outside the declared bounds, behavior is unchecked by this package
// (未検査、fuzz の証拠のみ).
package proof

import (
	"fmt"
	"maps"
	"slices"
	"testing"
)

// Bound declares the checked domain and expected coverage. Declare it with
// constant literals inside the owning Test function in a *_spec_test.go file
// so the trust ledger can match the declaration to the test receipt.
// Domain must describe the checked input.
// WantCases counts all attempted transitions, including WantAssumed exclusions.
// WantPerAction counts valid transitions by action name.
type Bound struct {
	Name, Claim   string
	Depth         int
	Domain        map[string]string
	WantCases     uint64
	WantAssumed   uint64
	WantPerAction map[string]uint64
}

// System describes an exploration. Init must return fresh values in the same
// order on each call. Actions must return actions in the same order for the same
// state. Step must call production code and be deterministic on replay.
// Actions, Name, Pre and Inv must not mutate state. If Key is set, it must
// encode the complete state without collisions.
type System[S, A any] struct {
	Init    func() []S
	Actions func(S) []A
	Name    func(A) string
	Pre     func(S, A) bool // Optional. False excludes a transition by assumption.
	Step    func(S, A) S
	Key     func(S) string // Optional. By default no states are deduplicated.
	Inv     func(S) error
}

// Result counts enqueued states (unique when Key is set), attempted
// transitions, exclusions, and valid transitions by action.
type Result struct {
	States      uint64
	Transitions uint64
	Assumed     uint64
	PerAction   map[string]uint64
}

// Exhaust fails the test if Run fails.
func Exhaust[S, A any](t testing.TB, b Bound, sys System[S, A]) {
	t.Helper()
	var result Result
	passed := false
	defer func() {
		if err := writeReceipt(t.Name(), b, result, passed); err != nil {
			t.Fatal(err)
		}
	}()
	var err error
	result, err = Run(b, sys)
	if err != nil {
		t.Fatal(err)
	}
	passed = true
}

// Run explores paths breadth first and recreates mutable states from their
// initial state for each branch. Every initial state and successful transition
// is checked, including successors that have already been visited.
func Run[S, A any](b Bound, sys System[S, A]) (Result, error) {
	result := Result{PerAction: make(map[string]uint64)}
	if sys.Init == nil || sys.Actions == nil || sys.Name == nil || sys.Step == nil || sys.Inv == nil || b.Depth < 0 {
		return result, fmt.Errorf("%s: incomplete system or invalid depth %d", b.Name, b.Depth)
	}
	if len(b.Domain) == 0 {
		return result, fmt.Errorf("%s: Domain must describe the checked input", b.Name)
	}
	type path struct {
		initial int
		actions []int
	}
	seen := make(map[string]struct{})
	var nextDepth []path
	visit := func(p path, childIndex int, state S, store bool) error {
		if err := sys.Inv(state); err != nil {
			trace := p.actions
			if childIndex >= 0 {
				trace = append(slices.Clone(trace), childIndex)
			}
			return fmt.Errorf("%s: initial state %d, actions %v: %w", b.Name, p.initial, trace, err)
		}
		if sys.Key != nil {
			key := sys.Key(state)
			if _, exists := seen[key]; exists {
				return nil
			}
			seen[key] = struct{}{}
		}
		result.States++
		if store {
			if childIndex >= 0 {
				p.actions = append(slices.Clone(p.actions), childIndex)
			}
			nextDepth = append(nextDepth, p)
		}
		return nil
	}
	initial := sys.Init()
	replay := func(p path) (S, error) {
		states := sys.Init()
		if len(states) != len(initial) {
			var zero S
			return zero, fmt.Errorf("%s: Init returned %d states on replay, want %d", b.Name, len(states), len(initial))
		}
		state := states[p.initial]
		for _, index := range p.actions {
			actions := sys.Actions(state)
			if index >= len(actions) {
				var zero S
				return zero, fmt.Errorf("%s: action index %d unavailable on replay of %v", b.Name, index, p.actions)
			}
			state = sys.Step(state, actions[index])
		}
		return state, nil
	}
	for i, state := range initial {
		if err := visit(path{initial: i}, -1, state, b.Depth > 0); err != nil {
			return result, err
		}
	}
	for depth := 0; depth < b.Depth; depth++ {
		currentDepth := nextDepth
		nextDepth = nil
		for _, p := range currentDepth {
			state, err := replay(p)
			if err != nil {
				return result, err
			}
			for index := range sys.Actions(state) {
				result.Transitions++
				branch, err := replay(p)
				if err != nil {
					return result, err
				}
				actions := sys.Actions(branch)
				if index >= len(actions) {
					return result, fmt.Errorf("%s: action index %d unavailable on replay of %v", b.Name, index, p.actions)
				}
				action := actions[index]
				name := sys.Name(action)
				if name == "" {
					return result, fmt.Errorf("%s: empty action name for %v", b.Name, action)
				}
				if _, ok := result.PerAction[name]; !ok {
					result.PerAction[name] = 0
				}
				if sys.Pre != nil && !sys.Pre(branch, action) {
					result.Assumed++
					continue
				}
				result.PerAction[name]++
				if err := visit(p, index, sys.Step(branch, action), depth+1 < b.Depth); err != nil {
					return result, err
				}
			}
		}
	}
	switch {
	case result.Transitions == 0:
		return result, fmt.Errorf("%s: vacuous check: no transitions", b.Name)
	case result.Transitions == result.Assumed:
		return result, fmt.Errorf("%s: vacuous check: all %d transitions excluded", b.Name, result.Transitions)
	case result.Transitions != b.WantCases || result.Assumed != b.WantAssumed:
		return result, fmt.Errorf("%s: transitions=%d (want %d), assumed=%d (want %d)", b.Name, result.Transitions, b.WantCases, result.Assumed, b.WantAssumed)
	}
	for _, name := range slices.Sorted(maps.Keys(result.PerAction)) {
		if result.PerAction[name] == 0 {
			return result, fmt.Errorf("%s: vacuous check: action %q has no valid transitions", b.Name, name)
		}
	}
	if !maps.Equal(result.PerAction, b.WantPerAction) {
		return result, fmt.Errorf("%s: valid transitions per action=%v (want %v)", b.Name, result.PerAction, b.WantPerAction)
	}
	return result, nil
}
