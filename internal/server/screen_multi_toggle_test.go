package server

import (
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/teststate"
)

// toggleScreen redraws the single multi-select question the way Claude Code
// does: arrows move the cursor, Space toggles the row under it, and Enter on
// Submit ends the question.
type toggleScreen struct {
	mu        sync.Mutex
	cursor    int
	checked   map[int]bool
	submitted bool
}

func (ts *toggleScreen) picture(base string) string {
	lines := strings.Split(base, "\n")
	row := 0
	for i, line := range lines {
		trim := strings.TrimLeft(line, " ❯")
		isOption := len(trim) > 3 && trim[0] >= '1' && trim[0] <= '9' && strings.HasPrefix(trim[1:], ". [")
		if !isOption && strings.TrimSpace(line) != "Submit" {
			continue
		}
		mark := "  "
		if ts.cursor == row {
			mark = "❯ "
		}
		if isOption {
			box := "[ ]"
			if ts.checked[row] {
				box = "[✔]"
			}
			lines[i] = mark + trim[:3] + box + trim[6:]
		} else {
			lines[i] = mark + "   Submit"
		}
		row++
	}
	return strings.Join(lines, "\n")
}

// A free input already checked on screen would be submitted with the answer,
// so an answer without text is refused and no key is sent.
func TestScreenPromptSpaceToggleRefusesCheckedFreeInput(t *testing.T) {
	teststate.Lock(t)
	s, p, input := screenTerminal(t, "claude-multi-toggle", "claude")
	paintScreen(p, strings.Replace(screenDialog(t, "claude-multi-toggle"), "4. [ ] Type", "4. [✔] Type", 1))
	scanScreen(s)
	d := screenRecord(t, s)
	resp := s.dispatch(&api.Request{ID: "answer", Method: api.MethodDecisionAnswer, Params: api.MarshalParams(api.DecisionAnswerParams{
		DecisionID: d.DecisionID, OptionIDs: []string{"1"},
	})})
	if resp.Err == nil {
		t.Fatal("answer submitted with a checked free input")
	}
	if keys, _ := os.ReadFile(input); len(keys) != 0 {
		t.Fatalf("keys sent: %q", keys)
	}
	if got, err := s.store.Decision(d.DecisionID); err != nil || got.Status != "pending" {
		t.Fatalf("decision after refusal: %+v %v", got, err)
	}
}

func TestScreenPromptAnswersSpaceToggleMultiSelect(t *testing.T) {
	teststate.Lock(t)
	s, p, input := screenTerminal(t, "claude-multi-toggle", "claude")
	base := screenDialog(t, "claude-multi-toggle")
	ts := &toggleScreen{checked: map[int]bool{}}
	scanScreen(s)
	d := screenRecord(t, s)
	if !d.MultiSelect || len(d.Options) != 3 {
		t.Fatalf("decision = %+v", d)
	}

	done := make(chan struct{})
	go func() {
		seen := 0
		for {
			select {
			case <-done:
				return
			case <-time.After(10 * time.Millisecond):
			}
			keys, _ := os.ReadFile(input)
			if len(keys) == seen {
				continue
			}
			ts.mu.Lock()
			rest := string(keys[seen:])
			for rest != "" {
				switch {
				case strings.HasPrefix(rest, "\x1b[B"):
					ts.cursor++
					rest = rest[3:]
				case strings.HasPrefix(rest, "\x1b[A"):
					ts.cursor--
					rest = rest[3:]
				case rest[0] == ' ':
					ts.checked[ts.cursor] = !ts.checked[ts.cursor]
					rest = rest[1:]
				case rest[0] == '\r':
					ts.submitted = ts.cursor == 4
					rest = rest[1:]
				default:
					rest = rest[1:]
				}
			}
			seen = len(keys)
			paintScreen(p, ts.picture(base))
			ts.mu.Unlock()
		}
	}()
	defer close(done)

	resp := s.dispatch(&api.Request{ID: "answer", Method: api.MethodDecisionAnswer, Params: api.MarshalParams(api.DecisionAnswerParams{
		DecisionID: d.DecisionID, OptionIDs: []string{"1", "3"},
	})})
	if resp.Err != nil {
		t.Fatalf("answer: %+v", resp.Err)
	}
	waitPromptCondition(t, func() bool { ts.mu.Lock(); defer ts.mu.Unlock(); return ts.submitted })
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if !ts.checked[0] || ts.checked[1] || !ts.checked[2] {
		t.Fatalf("checked = %v", ts.checked)
	}
	keys, _ := os.ReadFile(input)
	if strings.ContainsAny(string(keys), "123") {
		t.Fatalf("number keys were sent: %q", keys)
	}
}
