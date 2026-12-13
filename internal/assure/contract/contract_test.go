package contract

import "testing"

func TestChecks(t *testing.T) {
	for _, tc := range []struct {
		name  string
		check func(bool, string)
	}{
		{"requires", Requires}, {"ensures", Ensures}, {"invariant", Invariant},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.check(true, "holds")
			defer func() {
				if got, want := recover(), "contract: "+tc.name+": broken"; got != want {
					t.Errorf("panic = %v, want %q", got, want)
				}
			}()
			tc.check(false, "broken")
		})
	}
}

func TestOnGuardsEvaluation(t *testing.T) {
	evaluated := false
	predicate := func() bool {
		evaluated = true
		return true
	}
	if On {
		Requires(predicate(), "holds")
	}
	if evaluated != wantOn {
		t.Errorf("predicate evaluated = %t, want %t", evaluated, wantOn)
	}
}
