package layout

import (
	"testing"

	"github.com/kazuph/ikesu/internal/assure/proof"
)

func TestLeanLayoutDifferential(t *testing.T) {
	testLeanLayoutDifferential(t, proof.Bound{
		Name:  "lean-layout-operations",
		Claim: "Go and Lean agree after each reachable bounded transition",
		Depth: 4,
		Domain: map[string]string{
			"initial":    "New(1)",
			"operations": "one concrete input per admissible operation per state",
		},
		WantCases: 2846,
		WantPerAction: map[string]uint64{
			"0": 178, "1": 178, "2": 178, "3": 178, "4": 178, "5": 178, "6": 178, "7": 178,
			"8": 178, "9": 178, "10": 178, "11": 178, "12": 176, "13": 178, "14": 178, "15": 178,
		},
	})
}
