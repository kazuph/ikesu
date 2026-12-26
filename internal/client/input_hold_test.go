package client

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/endpoint"
	"github.com/kazuph/ikesu/internal/input"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/render"
)

// holdFixture is a display of a machine whose server announced a handoff.
func holdFixture(t *testing.T) (m *machineClient, e *managedEndpoint, message func(msg)) {
	t.Helper()
	m, _, _ = upgradeInputFixture(t)
	e = m.endpoints["local"]
	e.shownPane = 7
	message = func(message msg) {
		t.Helper()
		m.event(endpointEvent{id: "local", attempt: e.attempt, message: message})
	}
	return m, e, message
}

func typeKeys(t *testing.T, m *machineClient, keys string) {
	t.Helper()
	for _, event := range normalizeMachineInput((&input.Framer{}).Push([]byte(keys))) {
		if err := m.input(event); err != nil {
			t.Fatal(err)
		}
	}
}

// sentOn lists what was sent: the text, the answers, and the pane of held keys.
func sentOn(t *testing.T, c *endpointConnection) string {
	t.Helper()
	var out []string
	for _, message := range c.queue {
		text := message.Type
		if message.Type == "input" {
			data, err := decodeClipboardText(message.Data, "too long")
			if err != nil {
				t.Fatal(err)
			}
			text = string(data)
			if message.TargetPane != 0 {
				text += "@" + string(rune('0'+message.TargetPane))
			}
		}
		out = append(out, text)
	}
	return strings.Join(out, " ")
}

func reconnected(e *managedEndpoint) *endpointConnection {
	peer := endpoint.Current()
	e.connection = &endpointConnection{writer: &writer{available: peer.Generation, methods: peer.Methods}, wake: make(chan struct{}, 1)}
	return e.connection
}

func TestKeysTypedDuringAHandoffAreSentOnceAfterIt(t *testing.T) {
	m, e, message := holdFixture(t)
	old := e.connection
	typeKeys(t, m, "a")
	message(msg{Type: "input_hold"})
	typeKeys(t, m, "b\x1b[200~p\rq\x1b[201~")
	if got := sentOn(t, old); got != "a input_held" {
		t.Fatalf("sent %q before the handoff", got)
	}
	message(msg{Type: "restart", InputHeld: true})
	typeKeys(t, m, "c")
	next := reconnected(e)
	if err := m.endHold("local"); err != nil {
		t.Fatal(err)
	}
	typeKeys(t, m, "d")
	if got := sentOn(t, next); got != "b@7 \x1b[200~p\rq\x1b[201~@7 c@7 d" {
		t.Fatalf("sent %q after the handoff", got)
	}
	if m.notice != "" {
		t.Fatalf("notice %q", m.notice)
	}
	// The connection ends before the server handled them: say so, send nothing.
	m.fail("local", errors.New("gone"))
	if m.notice != endpoint.HeldInputLost || e.hold != nil {
		t.Fatalf("notice %q, hold %+v", m.notice, e.hold)
	}
}

func TestAFailedHandoffGivesTheKeysToTheOldServer(t *testing.T) {
	m, e, message := holdFixture(t)
	message(msg{Type: "input_hold"})
	typeKeys(t, m, "b")
	message(msg{Type: "input_resume", InputHeld: true})
	typeKeys(t, m, "c")
	if got := sentOn(t, e.connection); got != "input_held b@7 c" {
		t.Fatalf("sent %q", got)
	}
}

// Every case where nobody knows, or the destination may differ, drops the keys.
func TestHeldKeysAreDroppedWithANotice(t *testing.T) {
	restart := func(held bool) func(*machineClient, *managedEndpoint, func(msg)) {
		return func(_ *machineClient, e *managedEndpoint, message func(msg)) {
			message(msg{Type: "restart", InputHeld: held})
			reconnected(e)
		}
	}
	for name, step := range map[string]func(*machineClient, *managedEndpoint, func(msg)){
		"the answer came too late": restart(false),
		"the handoff failed and the answer came too late": func(_ *machineClient, _ *managedEndpoint, message func(msg)) {
			message(msg{Type: "input_resume"})
		},
		"the connection ended without a restart": func(m *machineClient, e *managedEndpoint, _ func(msg)) {
			m.fail("local", errors.New("gone"))
			reconnected(e)
		},
		"an older server came back": func(m *machineClient, e *managedEndpoint, message func(msg)) {
			restart(true)(m, e, message)
			e.connection.writer.methods = []string{"input"}
		},
		"an approval is on the screen": func(m *machineClient, e *managedEndpoint, message func(msg)) {
			restart(true)(m, e, message)
			e.guardApproval = shownApproval(t)
		},
		"it took too long": func(m *machineClient, e *managedEndpoint, message func(msg)) {
			restart(true)(m, e, message)
			if at := m.nextDeadline(); at.After(time.Now().Add(inputHoldLimit)) {
				t.Fatalf("nothing wakes the client before %v", at)
			}
			m.advance(time.Now().Add(inputHoldLimit))
			reconnected(e)
		},
		"too much was typed": func(m *machineClient, e *managedEndpoint, message func(msg)) {
			typeKeys(t, m, "\x1b[200~"+strings.Repeat("x", inputHoldBytes)+"\x1b[201~z")
			restart(true)(m, e, message)
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, e, message := holdFixture(t)
			message(msg{Type: "input_hold"})
			typeKeys(t, m, "secret")
			step(m, e, message)
			if err := m.endHold("local"); err != nil {
				t.Fatal(err)
			}
			if got := sentOn(t, e.connection); strings.ContainsAny(got, "@z") || strings.Contains(got, "s e c") {
				t.Fatalf("sent %q", got)
			}
			if m.notice != endpoint.HeldInputLost {
				t.Fatalf("notice %q", m.notice)
			}
		})
	}
}

func shownApproval(t *testing.T) approvalState {
	t.Helper()
	var s approvalState
	s.pending = []api.Decision{{DecisionID: "d1", Origin: &api.DecisionOrigin{PaneID: "p1"}}}
	s.pane, s.open, s.painted = "p1", "d1", "d1"
	return s
}

// A shortcut may move the focus: the keys before it go out, those after do not.
func TestHeldKeysStopAtAShortcut(t *testing.T) {
	m, e, message := holdFixture(t)
	message(msg{Type: "input_hold"})
	typeKeys(t, m, "a")
	if err := m.sendKeyAction("local", []byte("\x1b[91;9u"), "zoom", 0); err != nil {
		t.Fatal(err)
	}
	typeKeys(t, m, "b")
	message(msg{Type: "input_resume", InputHeld: true})
	if got := sentOn(t, e.connection); got != "input_held a@7" || m.notice != endpoint.HeldInputLost {
		t.Fatalf("sent %q, notice %q", got, m.notice)
	}
}

// A snapshot that is not on the screen yet does not say where a key goes.
func TestHeldKeysNameThePaneOnTheScreen(t *testing.T) {
	m, e, message := holdFixture(t)
	message(msg{Type: "input_hold"})
	typeKeys(t, m, "a")
	e.snapshot = &render.Input{State: model.New(".", 80, 24)}
	if shown := e.snapshot.State.FocusedManagedPane(); shown == 7 {
		t.Fatal("the new snapshot shows the same pane")
	}
	typeKeys(t, m, "b")
	message(msg{Type: "input_resume", InputHeld: true})
	if got := sentOn(t, e.connection); got != "input_held a@7 b@7" {
		t.Fatalf("sent %q", got)
	}
}

func TestAHandoffHoldsOnlyItsOwnKeys(t *testing.T) {
	m, e, message := holdFixture(t)
	other := &managedEndpoint{snapshot: e.snapshot, shownPane: 3}
	m.endpoints["other"] = other
	reconnected(other)
	message(msg{Type: "input_hold"})
	if err := m.sendInput("other", []byte("x")); err != nil {
		t.Fatal(err)
	}
	// Mouse and focus reports are as good as gone later; they are not kept.
	for _, report := range []string{"\x1b[<0;2;2M", "\x1b[I"} {
		if err := m.sendInput("local", []byte(report)); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.connection.enqueue(resizeMessage(m.size)); err != nil {
		t.Fatal(err)
	}
	if got := sentOn(t, other.connection); got != "x" {
		t.Fatalf("other machine got %q", got)
	}
	if got := sentOn(t, e.connection); got != "input_held \x1b[<0;2;2M \x1b[I resize" || len(e.hold.items) != 0 {
		t.Fatalf("sent %q, held %+v", got, e.hold.items)
	}
}

func TestKeysHeldThroughTwoHandoffs(t *testing.T) {
	m, e, message := holdFixture(t)
	message(msg{Type: "input_hold"})
	typeKeys(t, m, "a")
	message(msg{Type: "restart", InputHeld: true})
	reconnected(e)
	message(msg{Type: "input_hold"}) // before the first screen of the next server
	typeKeys(t, m, "b")
	message(msg{Type: "restart", InputHeld: true})
	last := reconnected(e)
	if err := m.endHold("local"); err != nil {
		t.Fatal(err)
	}
	if got := sentOn(t, last); got != "a@7 b@7" || m.notice != "" {
		t.Fatalf("sent %q, notice %q", got, m.notice)
	}
}

// An older server only says "restart": keys go on as before, with a notice.
func TestRestartOfAnOlderServerKeepsLaterKeys(t *testing.T) {
	m, e, message := holdFixture(t)
	message(msg{Type: "restart"})
	if m.notice != endpoint.HeldInputLost {
		t.Fatalf("notice %q", m.notice)
	}
	typeKeys(t, m, "a")
	next := reconnected(e)
	if err := m.endHold("local"); err != nil {
		t.Fatal(err)
	}
	if got := sentOn(t, next); got != "a" {
		t.Fatalf("sent %q", got)
	}
}

func TestClientUpgradeWaitsForHeldKeys(t *testing.T) {
	m, reader, _ := upgradeInputFixture(t)
	m.endpoints["local"].hold = &inputHold{}
	incoming := make(chan input.Event)
	close(incoming)
	var wait upgradeWait
	if err := m.prepareUpgrade(t.Context(), reader, incoming); !errors.As(err, &wait) {
		t.Fatalf("the client upgrades and forgets the held keys: %v", err)
	}
}

// A server may announce its replacement while the client waits to upgrade.
func TestClientUpgradeWaitsForAHoldThatBeginsMeanwhile(t *testing.T) {
	m, reader, _ := upgradeInputFixture(t)
	e := m.endpoints["local"]
	go func() { // the writer
		for range e.connection.wake {
			e.connection.queueMu.Lock()
			e.connection.queue = nil
			e.connection.queueMu.Unlock()
		}
	}()
	defer close(e.connection.wake)
	typeKeys(t, m, "a")
	e.connection.queueMu.Lock()
	e.connection.queue = nil
	e.connection.queueMu.Unlock()
	m.events = make(chan endpointEvent)
	go func() {
		m.events <- endpointEvent{id: "local", message: msg{Type: "input_hold"}}
	}()
	incoming := make(chan input.Event)
	close(incoming)
	var wait upgradeWait
	if err := m.prepareUpgrade(t.Context(), reader, incoming); !errors.As(err, &wait) {
		t.Fatalf("the client leaves in the middle of a handoff: %v", err)
	}
}
