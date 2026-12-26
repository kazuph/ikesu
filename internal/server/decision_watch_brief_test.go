package server

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/teststate"
)

// Across a restart, a watch tells every pending decision and every delivery
// once, and nothing about those that ended without it. A server from before
// brief lists sends every record, and the lines are the same.
func TestDecisionWatchTellsEachDecisionOnceAcrossARestart(t *testing.T) {
	teststate.Lock(t)
	for _, tc := range []struct {
		name  string
		brief bool
	}{{"brief list", true}, {"server that lists every record", false}} {
		t.Run(tc.name, func(t *testing.T) {
			home, err := os.MkdirTemp("/tmp", "ikesu-watch-brief-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(home) })
			state := filepath.Join(home, "state")
			s := newTestServer(t, "default")
			teststate.Setenv(t, "IKESU_STATE_DIR", state)
			asked := make(chan bool, 8)
			serveWatchUpgradeAPIWith(t, s, state, func(request *api.Request) {
				var p api.DecisionListParams
				if request.Method != api.MethodDecisionList || request.DecodeParams(&p) != nil || p.Status != "" {
					return
				}
				asked <- p.Brief
				if !tc.brief {
					request.Params = api.MarshalParams(api.DecisionListParams{})
				}
			})
			create := func(title string) string {
				t.Helper()
				time.Sleep(2 * time.Millisecond) // lists are in the order of the millisecond made
				var r api.DecisionResult
				apiOK(t, s.dir, api.MethodDecisionCreate, api.DecisionCreateParams{Kind: "ask", Title: title,
					Options: []api.DecisionOption{{ID: "yes", Label: "Yes", Role: "approve"}}}, &r)
				return r.Decision.DecisionID
			}
			yes := "yes"
			answer := func(id string) {
				t.Helper()
				var r api.DecisionResult
				apiOK(t, s.dir, api.MethodDecisionAnswer, api.DecisionAnswerParams{DecisionID: id, OptionID: &yes, Responder: "fixture"}, &r)
			}
			// late gives an answered decision a delivery that only the server knows.
			late := func(id string) {
				s.app.Do(func() {
					if s.screenPrompts.late == nil {
						s.screenPrompts.late = map[string]*lateCodexQuestion{}
					}
					s.screenPrompts.late[id] = &lateCodexQuestion{checking: true, delivery: &api.DecisionDelivery{Status: "delivered", Text: "x"}}
				})
			}
			env := append(os.Environ(), "HOME="+home, "IKESU_STATE_DIR="+state, "IKESU_SOCKET_PATH=", watchUpgradeTestExec+"=1")
			old, newer, _ := installWatchUpgradeTestBinaries(t, home)
			// watch reads the lines of a new watch up to one for a decision made
			// after the watch has listed the others.
			watch := func(binary, last string) ([]string, func()) {
				t.Helper()
				next, stop := startWatchLines(t, binary, env)
				var got []string
				if line := next(); line.Event != "machine_up" {
					t.Fatalf("first line: %+v", line)
				}
				if !<-asked {
					t.Fatal("the watch did not ask for a brief list")
				}
				create(last)
				for {
					line := next()
					if line.Decision == nil {
						t.Fatalf("line without a decision: %+v", line)
					}
					if line.Decision.Title == "" || len(line.Decision.Options) == 0 {
						t.Errorf("line without its record: %+v", line.Decision)
					}
					got = append(got, line.Event+" "+line.Decision.Title)
					if line.Decision.Title == last {
						return got, stop
					}
				}
			}

			answer(create("ended before"))
			delivered := create("delivered")
			answer(delivered)
			told := create("told, ends while away")
			late(delivered)
			got, stop := watch(old, "end of first")
			if want := []string{"resolved delivered", "created told, ends while away", "created end of first"}; !slices.Equal(got, want) {
				t.Fatalf("first watch: %q, want %q", got, want)
			}
			stop()

			answer(told)
			answer(create("made and ended while away"))
			create("made while away")
			lateAway := create("delivered while away")
			answer(lateAway)
			late(lateAway)
			got, stop = watch(newer, "end of second")
			if want := []string{"resolved delivered", "created end of first", "created made while away", "resolved delivered while away", "created end of second"}; !slices.Equal(got, want) {
				t.Fatalf("second watch: %q, want %q", got, want)
			}
			stop()
		})
	}
}

// A delivery known to the server only moves to the store, or turns up, while a
// brief list is made. Looking for the peer comes between the read and the rows
// after the first, on the app loop, which is where both happen.
func TestBriefDecisionListKeepsDeliveriesThatMoveMeanwhile(t *testing.T) {
	f := newApproverFixture(t)
	delegableDecision(t, f) // makes the list look for its peer
	store, err := f.s.db()
	if err != nil {
		t.Fatal(err)
	}
	answered := func(at time.Duration) string {
		t.Helper()
		d, err := store.CreateDecision(api.DecisionCreateParams{Kind: "ask", Title: "x",
			Options: []api.DecisionOption{{ID: "yes", Label: "Yes", Role: "approve"}}}, time.Now().Add(at))
		if err != nil {
			t.Fatal(err)
		}
		yes := "yes"
		if _, err := store.AnswerDecision(api.DecisionAnswerParams{DecisionID: d.DecisionID, OptionID: &yes}, time.Now()); err != nil {
			t.Fatal(err)
		}
		return d.DecisionID
	}
	moves, turnsUp, plain := answered(time.Second), answered(2*time.Second), answered(3*time.Second)
	late := func() *lateCodexQuestion {
		return &lateCodexQuestion{checking: true, delivery: &api.DecisionDelivery{Status: "pending", Text: "x"}}
	}
	f.do(func() {
		f.s.screenPrompts.late = map[string]*lateCodexQuestion{}
		f.s.screenPrompts.verifying = map[string]*lateCodexQuestion{moves: late()}
	})
	look := guardSeesPane
	guardSeesPane = func(s *Server, peer int) bool {
		delete(s.screenPrompts.verifying, moves)
		s.screenPrompts.late[turnsUp] = late()
		return look(s, peer)
	}
	defer func() { guardSeesPane = look }()
	resp := f.s.decisionReadOffLoop(&api.Request{ID: "l", Method: api.MethodDecisionList, PeerPID: f.detached, Params: api.MarshalParams(api.DecisionListParams{Brief: true})})
	var list api.DecisionListResult
	if resp.Err != nil || json.Unmarshal(resp.Result, &list) != nil {
		t.Fatalf("list: %+v", resp.Err)
	}
	var got []string
	for _, d := range list.Decisions[1:] {
		if d.Delivery == nil || d.Delivery.Status != "pending" || d.Answer == nil {
			t.Errorf("%s has lost its delivery or record: %+v", d.DecisionID, d)
		}
		got = append(got, d.DecisionID)
	}
	if !slices.Equal(got, []string{moves, turnsUp}) || len(list.Resolved) != 1 || list.Resolved[plain] != "answered" {
		t.Errorf("listed %q with %v, want %q with %s answered", got, list.Resolved, []string{moves, turnsUp}, plain)
	}
}

func startWatchLines(t *testing.T, binary string, env []string) (next func() watchedUpgradeLine, stop func()) {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "decision", "watch")
	cmd.Env, cmd.Stdout, cmd.Stderr = env, write, os.Stderr
	err = cmd.Start()
	write.Close()
	if err != nil {
		read.Close()
		t.Fatal(err)
	}
	decoder := json.NewDecoder(read)
	next = func() watchedUpgradeLine {
		t.Helper()
		if err := read.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		var line watchedUpgradeLine
		if err := decoder.Decode(&line); err != nil {
			t.Fatal(err)
		}
		return line
	}
	stop = sync.OnceFunc(func() { _ = cmd.Process.Kill(); _ = cmd.Wait(); read.Close() })
	t.Cleanup(stop)
	return next, stop
}

// rewriteRequest passes the request in line through change.
func rewriteRequest(line []byte, change func(*api.Request)) []byte {
	var request api.Request
	if json.Unmarshal(line, &request) != nil {
		return line
	}
	change(&request)
	var out bytes.Buffer
	if api.WriteRequest(&out, request) != nil {
		return line
	}
	return out.Bytes()
}
