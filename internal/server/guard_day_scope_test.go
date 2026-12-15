package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/teststate"
)

func guardOptionIDs(options []api.DecisionOption) []string {
	var out []string
	for _, o := range options {
		out = append(out, o.ID)
	}
	return out
}

// BUG-5（2026-12-14）: 生の decision.create は、command_guard の選択肢に「1日許可」を入れられない。
// Origin.Cwd を "/" にしても、day:/ は書けない。
func TestGuardRawDecisionCannotOfferDayAllow(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "guard-day-scope")
	t.Cleanup(s.sup.KillAll)
	options := []api.DecisionOption{
		{ID: "approve", Label: "承認", Role: "approve"},
		{ID: "day_allow", Label: "1日許可", Role: "approve"},
		{ID: "reject", Label: "却下", Role: "reject"},
	}
	resp := s.decisionRequest(&api.Request{ID: "create", Method: api.MethodDecisionCreate, PeerPID: os.Getpid(), Params: api.MarshalParams(api.DecisionCreateParams{
		Kind: "command_guard", Title: "試験", Origin: &api.DecisionOrigin{PaneID: "p1", Cwd: "/"}, Options: options,
	})})
	if resp.Err != nil {
		t.Fatal(resp.Err)
	}
	var created api.DecisionResult
	if err := json.Unmarshal(resp.Result, &created); err != nil {
		t.Fatal(err)
	}
	if ids := guardOptionIDs(created.Decision.Options); slices.Contains(ids, "day_allow") {
		t.Fatalf("raw command_guard decision kept day_allow: %v", ids)
	}
	// ほかの種類の判断待ちの選択肢は変えない。
	resp = s.decisionRequest(&api.Request{ID: "create2", Method: api.MethodDecisionCreate, Params: api.MarshalParams(api.DecisionCreateParams{
		Kind: "ask", Title: "試験", Options: options,
	})})
	if resp.Err != nil {
		t.Fatal(resp.Err)
	}
	if err := json.Unmarshal(resp.Result, &created); err != nil || !slices.Contains(guardOptionIDs(created.Decision.Options), "day_allow") {
		t.Fatalf("non-guard options changed: %+v %v", created.Decision.Options, err)
	}
}

func TestGuardDayAllowOfferedOnlyForBoundNarrowScope(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	project := filepath.Join(home, "project")
	if err := os.MkdirAll(project, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	bound := guardExecutionBinding{Owner: os.Getpid(), ProcessStart: "start"}
	for _, tc := range []struct {
		cwd     string
		binding guardExecutionBinding
		want    bool
	}{
		{project, bound, true},
		{project, guardExecutionBinding{}, false},
		{"/", bound, false},
		{home, bound, false},
		{base, bound, false},
		{"/tmp", bound, false},
		{"", bound, false},
	} {
		p := api.DecisionCreateParams{Kind: "command_guard", Origin: &api.DecisionOrigin{Cwd: tc.cwd}}
		if got := guardDayAllowOffered(p, tc.binding); got != tc.want {
			t.Errorf("cwd=%q bound=%v: got %v want %v", tc.cwd, tc.binding.Owner > 1, got, tc.want)
		}
	}
}
