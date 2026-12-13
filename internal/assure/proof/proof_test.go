package proof

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func counterSystem() System[int, int] {
	return System[int, int]{
		Init:    func() []int { return []int{0} },
		Actions: func(int) []int { return []int{1, 2} },
		Name:    strconv.Itoa,
		Step:    func(s, a int) int { return s + a },
		Inv:     func(int) error { return nil },
	}
}

func TestBrokenStepReportsTrace(t *testing.T) {
	sys := counterSystem()
	sys.Step = func(s, a int) int {
		if s == 1 && a == 2 {
			return -1
		}
		return s + a
	}
	sys.Inv = func(s int) error {
		if s < 0 {
			return errors.New("negative state")
		}
		return nil
	}
	_, err := Run(Bound{Domain: map[string]string{"counter": "fixture"}, Name: "broken", Depth: 2}, sys)
	checkError(t, err, "actions [0 1]: negative state")
}

func TestWantCasesMismatch(t *testing.T) {
	_, err := Run(Bound{Domain: map[string]string{"counter": "fixture"}, Name: "count", Depth: 1, WantCases: 3}, counterSystem())
	checkError(t, err, "transitions=2 (want 3)")
}

func TestVacuity(t *testing.T) {
	t.Run("all excluded", func(t *testing.T) {
		sys := counterSystem()
		sys.Pre = func(int, int) bool { return false }
		_, err := Run(Bound{Domain: map[string]string{"counter": "fixture"}, Name: "all excluded", Depth: 1, WantCases: 2, WantAssumed: 2}, sys)
		checkError(t, err, "all 2 transitions excluded")
	})
	t.Run("no transitions", func(t *testing.T) {
		_, err := Run(Bound{Domain: map[string]string{"counter": "fixture"}, Name: "no transitions"}, counterSystem())
		checkError(t, err, "no transitions")
	})
	t.Run("one action excluded", func(t *testing.T) {
		sys := counterSystem()
		sys.Pre = func(_, a int) bool { return a == 1 }
		_, err := Run(Bound{Domain: map[string]string{"counter": "fixture"}, Name: "excluded action", Depth: 1, WantCases: 2, WantAssumed: 1, WantPerAction: map[string]uint64{"1": 1}}, sys)
		checkError(t, err, "action \"2\" has no valid transitions")
	})
}

func TestReplayIsolatesMutableBranches(t *testing.T) {
	sys := System[[]int, int]{
		Init:    func() [][]int { return [][]int{{0}, {10}} },
		Actions: func([]int) []int { return []int{1, 2} },
		Name:    strconv.Itoa,
		Pre:     func(s []int, a int) bool { return s[0] != 1 || a != 2 },
		Step:    func(s []int, a int) []int { s[0] += a; return s },
		Key:     func(s []int) string { return strconv.Itoa(s[0]) },
	}
	var snapshots []int
	sys.Inv = func(s []int) error {
		snapshots = append(snapshots, s[0])
		return nil
	}
	got, err := Run(Bound{Domain: map[string]string{"counter": "fixture"}, Name: "search", Depth: 2, WantCases: 12, WantAssumed: 1, WantPerAction: map[string]uint64{"1": 6, "2": 5}}, sys)
	if err != nil || got.States != 10 || got.Transitions != 12 || got.Assumed != 1 {
		t.Fatalf("Run = %+v, %v; invariant visited %v", got, err, snapshots)
	}
	want := []int{0, 10, 1, 2, 11, 12, 2, 3, 4, 12, 13, 13, 14}
	if len(snapshots) != len(want) {
		t.Fatalf("invariant visited %v, want %v", snapshots, want)
	}
	for i := range want {
		if snapshots[i] != want[i] {
			t.Fatalf("invariant visited %v, want %v", snapshots, want)
		}
	}
}

func TestReceiptRecordsSuccessAndFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "receipt.jsonl")
	t.Setenv("ASSURE_PROOF_RECEIPT", path)
	t.Setenv("ASSURE_PROOF_PACKAGE", "example/proof")
	sys := counterSystem()
	b := Bound{Domain: map[string]string{"counter": "fixture"}, Name: "receipt", Depth: 1, WantCases: 2, WantPerAction: map[string]uint64{"1": 1, "2": 1}}
	Exhaust(t, b, sys)
	expectFatal(t, func(tb testing.TB) {
		b.WantCases++
		Exhaust(tb, b, sys)
	})
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const prefix = `{"package":"example/proof","test":"TestReceiptRecordsSuccessAndFailure","name":"receipt","bound_sha256":"`
	const counts = `","states":3,"transitions":2,"assumed":0,"per_action":{"1":1,"2":1},"ok":`
	want := prefix + "04ab1088c810b65573f808d2a366a77210d320e1b2f537e2f01e5ce05c04ae64" + counts + "true}\n" +
		prefix + "53d943b15368bc74869a219b12c7e2c8b3e0b81d26ba74de59689420c4773be6" + counts + "false}\n"
	if string(raw) != want {
		t.Fatalf("receipt = %s, want %s", raw, want)
	}
}

func checkError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Run error = %v, want it to contain %q", err, want)
	}
}

type recordingTB struct{ testing.TB }

func (recordingTB) Fatal(args ...any) { panic("test fatal") }

func expectFatal(t *testing.T, run func(testing.TB)) {
	t.Helper()
	defer func() {
		if got := recover(); got != "test fatal" {
			t.Errorf("panic = %v, want the fake Fatal marker", got)
		}
	}()
	run(recordingTB{TB: t})
}
