package proof

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

type fatalMessage string

type recordingTB struct{ testing.TB }

func (recordingTB) Helper() {}
func (recordingTB) Fatalf(format string, args ...any) {
	panic(fatalMessage(fmt.Sprintf(format, args...))) // PANIC: この偽の testing.TB だけが Fatalf の呼び出しを捕まえる。
}

func expectFatal(t *testing.T, want string, run func(testing.TB)) {
	t.Helper()
	defer func() {
		if message, ok := recover().(fatalMessage); !ok || !strings.Contains(string(message), want) {
			t.Errorf("failure = %q, want message containing %q", message, want)
		}
	}()
	run(recordingTB{TB: t})
}

func counterSystem() System[int, int] {
	return System[int, int]{
		Init:    func() []int { return []int{0} },
		Actions: func(int) []int { return []int{1, 2} },
		Step:    func(s, a int) (int, bool) { return s + a, true },
		Inv:     func(int) error { return nil },
	}
}

func TestBrokenStepReportsTrace(t *testing.T) {
	sys := counterSystem()
	sys.Step = func(s, a int) (int, bool) {
		if s == 1 && a == 2 {
			return -1, true
		}
		return s + a, true
	}
	sys.Inv = func(s int) error {
		if s < 0 {
			return errors.New("negative state")
		}
		return nil
	}
	expectFatal(t, "actions [1 2]: negative state", func(tb testing.TB) {
		Exhaust(tb, Bound{Name: "broken", Depth: 2, WantCases: 6}, sys)
	})
}

func TestWantCasesMismatch(t *testing.T) {
	expectFatal(t, "transitions=2 (want 3)", func(tb testing.TB) {
		Exhaust(tb, Bound{Name: "count", Depth: 1, WantCases: 3}, counterSystem())
	})
}

func TestVacuity(t *testing.T) {
	t.Run("all excluded", func(t *testing.T) {
		sys := counterSystem()
		sys.Step = func(int, int) (int, bool) { return 0, false }
		expectFatal(t, "all 2 transitions excluded", func(tb testing.TB) {
			Exhaust(tb, Bound{Name: "all excluded", Depth: 1, WantCases: 2, WantAssumed: 2}, sys)
		})
	})
	t.Run("no transitions", func(t *testing.T) {
		expectFatal(t, "no transitions", func(tb testing.TB) {
			Exhaust(tb, Bound{Name: "no transitions"}, counterSystem())
		})
	})
}

func TestBreadthFirstDedupAndAssumptions(t *testing.T) {
	sys := counterSystem()
	sys.Step = func(s, a int) (int, bool) { return s + a, s != 1 || a != 2 }
	sys.Key = func(s int) string { return fmt.Sprint(s) }
	var seen []int
	sys.Inv = func(s int) error {
		seen = append(seen, s)
		return nil
	}
	got := Exhaust(t, Bound{Name: "search", Depth: 2, WantCases: 6, WantAssumed: 1}, sys)
	if got != (Result{States: 5, Transitions: 6, Assumed: 1}) || fmt.Sprint(seen) != "[0 1 2 2 3 4]" {
		t.Fatalf("Exhaust = %+v, invariant visited %v", got, seen)
	}
}
