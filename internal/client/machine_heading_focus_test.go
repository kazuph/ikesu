package client

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/kazuph/ikesu/internal/endpoint"
	"github.com/kazuph/ikesu/internal/input"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/render"
	"github.com/kazuph/ikesu/internal/tui"
)

// headingFixture is cycleFixture with a terminal to paint into.
func headingFixture(t *testing.T) *machineClient {
	t.Helper()
	m := cycleFixture(t)
	out, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.Close() })
	m.out, m.size = out, tui.Winsize{Cols: 120, Rows: 40}
	return m
}

func headingKey(code rune) input.Event {
	return input.Event{Kind: input.KindKey, Key: uv.Key{Code: code}, Raw: []byte{byte(code)}}
}

func queued(e *managedEndpoint, kind string) []msg {
	var out []msg
	for _, item := range e.connection.queue {
		if item.Type == kind {
			out = append(out, item)
		}
	}
	return out
}

// ⌘J/⌘K stop at the machine and section headings in the order they are
// drawn, and Enter folds the heading without typing into the pane.
func TestWorkspaceCycleStopsAtHeadingsAndEnterFolds(t *testing.T) {
	t.Parallel()
	m := headingFixture(t)
	local, mini := m.endpoints["local"], m.endpoints["mini"]
	local.snapshot.State.Active = 1
	want := []render.SidebarStop{
		{Kind: render.StopSection, Machine: "local", Section: model.SectionNone},
		{Kind: render.StopWorkspace, Machine: "local", Workspace: local.snapshot.State.Workspaces[0].ID},
		{Kind: render.StopWorkspace, Machine: "local", Workspace: local.snapshot.State.Workspaces[1].ID},
		{Kind: render.StopMachine, Machine: "mini"},
		{Kind: render.StopWorkspace, Machine: "mini", Workspace: mini.snapshot.State.Workspaces[0].ID},
		{Kind: render.StopWorkspace, Machine: "mini", Workspace: mini.snapshot.State.Workspaces[1].ID},
	}
	if got := m.sidebarStops(); len(got) != len(want) {
		t.Fatalf("stops %+v want %+v", got, want)
	} else {
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("stop %d = %+v want %+v", i, got[i], want[i])
			}
		}
	}
	if !m.workspaceCycleInput(cycleKey('j')) {
		t.Fatal("cycle key not handled")
	}
	if m.pending != nil || m.headingFocus == nil || *m.headingFocus != want[3] {
		t.Fatalf("did not stop at the mini heading: pending %+v focus %+v", m.pending, m.headingFocus)
	}
	if err := m.input(headingKey(uv.KeyEnter)); err != nil {
		t.Fatal(err)
	}
	if !m.sidebar.Collapsed["mini"] || m.headingFocus == nil {
		t.Fatalf("Enter did not fold mini: %+v focus %+v", m.sidebar.Collapsed, m.headingFocus)
	}
	for _, e := range m.endpoints {
		if len(queued(e, "input")) != 0 {
			t.Fatal("Enter on a heading reached a pane")
		}
	}
	if local.approvalInput != nil {
		t.Fatal("Enter on a heading counted as typing")
	}
	// mini's spaces are folded away, so the next stop wraps to local's heading.
	if !m.workspaceCycleInput(cycleKey('j')) || m.headingFocus == nil || *m.headingFocus != want[0] {
		t.Fatalf("folded spaces were not skipped: %+v", m.headingFocus)
	}
	if err := m.input(headingKey(uv.KeyEnter)); err != nil {
		t.Fatal(err)
	}
	toggles := queued(local, "section_toggle")
	if len(toggles) != 1 || toggles[0].Section == nil || *toggles[0].Section != string(model.SectionNone) {
		t.Fatalf("section toggle not sent: %+v", toggles)
	}
	if err := m.input(headingKey(uv.KeyEscape)); err != nil {
		t.Fatal(err)
	}
	if m.headingFocus != nil || len(queued(local, "input")) != 0 {
		t.Fatal("Esc did not just leave the heading")
	}
	// From a heading, the next stop is the space below it.
	m.sidebar.Collapsed["mini"] = false
	if !m.workspaceCycleInput(cycleKey('j')) || m.headingFocus == nil || *m.headingFocus != want[3] {
		t.Fatalf("did not return to the mini heading: %+v", m.headingFocus)
	}
	if !m.workspaceCycleInput(cycleKey('j')) || m.headingFocus != nil || m.pending == nil || m.pending.id != "mini" || m.pending.workspace != want[4].Workspace {
		t.Fatalf("did not move to mini's first space: %+v", m.pending)
	}
}

func TestHeadingFocusLetsOtherKeysAndOverlaysThrough(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"letter", "dialog", "click"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := headingFixture(t)
			local := m.endpoints["local"]
			m.headingFocus = &render.SidebarStop{Kind: render.StopMachine, Machine: "mini"}
			event := headingKey('a')
			switch name {
			case "dialog":
				local.snapshot.Dialog = &render.Dialog{}
				event = headingKey(uv.KeyEnter)
			case "click":
				event = input.Event{Kind: input.KindMouseClick}
			}
			handled, err := m.headingFocusInput(event)
			if err != nil {
				t.Fatal(err)
			}
			if handled || m.headingFocus != nil || m.sidebar.Collapsed["mini"] {
				t.Fatalf("heading kept the key: handled %v focus %+v folded %+v", handled, m.headingFocus, m.sidebar.Collapsed)
			}
		})
	}
}

func TestHeadingFocusEnterFoldsHQ(t *testing.T) {
	t.Parallel()
	m := headingFixture(t)
	m.oyagoiStore.path = filepath.Join(t.TempDir(), "oyagoi.json")
	ws := m.endpoints["mini"].snapshot.State.Workspaces[0]
	ws.Generation = "g1"
	m.session = "local"
	m.endpoints["mini"].profile.Session = "session-A"
	selection := oyagoiSelection{Machine: "mini", Session: "session-A", Workspace: ws.ID, Generation: ws.Generation}
	if err := m.oyagoiStore.set(&selection); err != nil {
		t.Fatal(err)
	}
	if err := m.refreshOyagoi(); err != nil {
		t.Fatal(err)
	}
	if stops := m.sidebarStops(); len(stops) == 0 || stops[0].Kind != render.StopOyagoi {
		t.Fatalf("HQ heading is not the first stop: %+v", stops)
	}
	m.headingFocus = &render.SidebarStop{Kind: render.StopOyagoi}
	if err := m.paint(); err != nil {
		t.Fatal(err)
	}
	if err := m.input(headingKey(uv.KeyEnter)); err != nil {
		t.Fatal(err)
	}
	got, err := m.oyagoiStore.load()
	if err != nil || got == nil || !got.Collapsed {
		t.Fatalf("Enter did not fold HQ: %+v %v", got, err)
	}
}

// Moving along the headings and folding one is not typing in the pane, so
// the approval popup is not held back; a letter still is typing.
func TestHeadingKeysDoNotHoldBackApproval(t *testing.T) {
	t.Parallel()
	m := headingFixture(t)
	local := m.endpoints["local"]
	local.snapshot.State.Active = 1
	for _, event := range []input.Event{cycleKey('j'), headingKey(uv.KeyEnter), headingKey(uv.KeyEscape)} {
		if err := m.input(event); err != nil {
			t.Fatal(err)
		}
		if len(local.approvalInput) != 0 || len(m.endpoints["mini"].approvalInput) != 0 {
			t.Fatalf("%+v counted as typing", event.Key)
		}
	}
	// A key the client does not take stays typing, even if the server may
	// use it for a heading: the client cannot know that in time.
	if err := m.input(headingKey('a')); err != nil {
		t.Fatal(err)
	}
	if len(local.approvalInput) != 1 {
		t.Fatal("a letter was not counted as typing")
	}
	before := local.approvalInput
	stamp := map[string]time.Time{}
	for k, v := range before {
		stamp[k] = v
	}
	local.processedInput = local.connection.lastSentInput()
	if err := m.input(cycleKey('j')); err != nil {
		t.Fatal(err)
	}
	if m.headingFocus == nil && m.pending == nil {
		t.Fatal("cycle key not handled")
	}
	for k, v := range stamp {
		if !local.approvalInput[k].Equal(v) {
			t.Fatal("a sidebar move replaced the last typing time")
		}
	}
}

// A heading that is not drawn never takes Enter.
func TestHiddenSidebarHasNoHeadingStops(t *testing.T) {
	t.Parallel()
	m := headingFixture(t)
	m.endpoints["local"].snapshot.State.SidebarVisible = false
	for _, stop := range m.sidebarStops() {
		if stop.IsHeading() {
			t.Fatalf("hidden sidebar stops at %+v", stop)
		}
	}
}

// When the heading went away, Enter only leaves it.
func TestStaleHeadingEnterDoesNothing(t *testing.T) {
	t.Parallel()
	m := headingFixture(t)
	m.headingFocus = &render.SidebarStop{Kind: render.StopSection, Machine: "local", Section: model.SectionWork}
	if err := m.input(headingKey(uv.KeyEnter)); err != nil {
		t.Fatal(err)
	}
	if m.headingFocus != nil || len(queued(m.endpoints["local"], "section_toggle")) != 0 || len(queued(m.endpoints["local"], "input")) != 0 {
		t.Fatal("stale heading folded or leaked Enter")
	}
}

// With one machine the server keeps the heading. The client cannot know in
// time whether the server used Enter, so Enter still counts as typing.
func TestServerHeadingEnterStillCountsAsTyping(t *testing.T) {
	t.Parallel()
	m := headingFixture(t)
	m.order = []string{"local"}
	local := m.endpoints["local"]
	local.snapshot.SectionKeyFocus = model.SectionNone
	if err := m.input(headingKey(uv.KeyEnter)); err != nil {
		t.Fatal(err)
	}
	if len(local.approvalInput) != 1 {
		t.Fatal("Enter sent to the server was not counted as typing")
	}
}

// + on a section heading is its [new]: a space in that machine and section.
func TestPlusOnSectionHeadingMakesASpace(t *testing.T) {
	t.Parallel()
	m := headingFixture(t)
	m.endpoints["mini"].snapshot.State.Workspaces[1].Section = model.SectionWork
	m.headingFocus = &render.SidebarStop{Kind: render.StopSection, Machine: "mini", Section: model.SectionWork}
	if err := m.paint(); err != nil {
		t.Fatal(err)
	}
	if err := m.input(input.Event{Kind: input.KindKey, Key: uv.Key{Code: '=', Mod: uv.ModShift, Text: "+"}}); err != nil {
		t.Fatal(err)
	}
	if m.headingFocus != nil {
		t.Fatal("heading kept after +")
	}
	var sent []msg
	for _, item := range m.endpoints["mini"].connection.queue {
		if item.Type == "workspace_new" {
			sent = append(sent, item)
		}
	}
	if len(sent) != 1 || sent[0].Section == nil || *sent[0].Section != string(model.SectionWork) {
		t.Fatalf("no new space in mini's work section: %+v", sent)
	}
	if len(queued(m.endpoints["local"], "input")) != 0 || len(queued(m.endpoints["mini"], "input")) != 0 {
		t.Fatal("+ reached a pane")
	}
}

// prefix then o opens the runaway warning's details and leaves prefix mode.
func TestRunawayToastKeyLeavesPrefix(t *testing.T) {
	t.Parallel()
	m := headingFixture(t)
	local := m.endpoints["local"]
	local.snapshot.Prefix = true
	m.runawayToast = runawaySelection{machine: "local", id: "r1"}
	if !m.runawayToastKey(input.Event{Kind: input.KindKey, Key: uv.Key{Code: 'o'}}) {
		t.Fatal("prefix+o was not taken for the runaway warning")
	}
	inputs := queued(local, "input")
	if len(inputs) != 1 || !inputs[0].EndPrefix || len(inputs[0].Data) != 0 {
		t.Fatalf("prefix mode was not left: %+v", inputs)
	}
	local.snapshot.Prefix = false
	if m.runawayToastKey(input.Event{Kind: input.KindKey, Key: uv.Key{Code: 'o'}}) {
		t.Fatal("o without prefix was taken")
	}
}

// A machine removed while its heading is focused: + does nothing (no panic).
func TestPlusOnRemovedMachineHeadingIsIgnored(t *testing.T) {
	t.Parallel()
	m := headingFixture(t)
	m.headingFocus = &render.SidebarStop{Kind: render.StopMachine, Machine: "gone"}
	if err := m.input(input.Event{Kind: input.KindKey, Key: uv.Key{Code: '+', Text: "+"}}); err != nil {
		t.Fatal(err)
	}
	if m.headingFocus != nil {
		t.Fatal("stale heading kept")
	}
	if err := m.createWorkspaceInSection("gone", nil); err == nil {
		t.Fatal("a missing machine was not refused")
	}
}

// Without input receipts the client cannot know whether the prefix is still
// unused, so prefix+o goes to the server as before.
func TestRunawayToastKeyNeedsReceipts(t *testing.T) {
	t.Parallel()
	m := headingFixture(t)
	local := m.endpoints["local"]
	local.snapshot.Prefix = true
	local.connection.writer.available = endpoint.InputReceiptGeneration - 1
	m.runawayToast = runawaySelection{machine: "local", id: "r1"}
	if m.runawayToastKey(input.Event{Kind: input.KindKey, Key: uv.Key{Code: 'o'}}) {
		t.Fatal("took prefix+o without receipts")
	}
}

// ⌘J/⌘K also stop at the active machine's plugin headings (マシン, usage,
// ...) after every space, and Enter asks that machine to fold the plugin.
// A server that cannot fold by key keeps them out of the stops.
func TestWorkspaceCycleStopsAtPluginHeadingsAndEnterFolds(t *testing.T) {
	t.Parallel()
	m := headingFixture(t)
	local := m.endpoints["local"]
	panel := &render.SidebarPanel{Rules: true, Sections: []render.SidebarPanelSection{
		{Key: "resources.1m.sh", Title: "マシン", Lines: []render.SidebarPanelLine{{Text: "CPU 40%"}}},
		{Key: "usage.5m.sh", Title: "usage", Lines: []render.SidebarPanelLine{{Text: "Claude W 12%"}}},
	}}
	local.snapshot.SidebarPanel = panel
	local.snapshot.State.SidebarPanelRows = render.SidebarPanelRows(panel, local.snapshot.State.SidebarArea().H-5)
	stops := m.sidebarStops()
	machinePanel := render.SidebarStop{Kind: render.StopPanel, Machine: "local", Panel: "resources.1m.sh"}
	usagePanel := render.SidebarStop{Kind: render.StopPanel, Machine: "local", Panel: "usage.5m.sh"}
	if n := len(stops); n < 3 || stops[n-2] != machinePanel || stops[n-1] != usagePanel {
		t.Fatalf("plugin headings are not the last stops: %+v", stops)
	}
	// From the first heading, ⌘K wraps to the last plugin heading.
	m.headingFocus = &stops[0]
	if !m.workspaceCycleInput(cycleKey('k')) || m.headingFocus == nil || *m.headingFocus != usagePanel {
		t.Fatalf("cmd+k did not wrap to the usage heading: %+v", m.headingFocus)
	}
	if m.panelKeyFocus() != "usage.5m.sh" {
		t.Fatalf("panel focus = %q", m.panelKeyFocus())
	}
	if err := m.input(headingKey(uv.KeyEnter)); err != nil {
		t.Fatal(err)
	}
	toggles := queued(local, endpoint.SidebarPanelToggle)
	if len(toggles) != 1 || toggles[0].PanelKey == nil || *toggles[0].PanelKey != "usage.5m.sh" {
		t.Fatalf("plugin toggle not sent: %+v", toggles)
	}
	for _, e := range m.endpoints {
		if len(queued(e, "input")) != 0 {
			t.Fatal("Enter on a plugin heading reached a pane")
		}
	}
	if err := m.input(headingKey(uv.KeyEscape)); err != nil || m.headingFocus != nil {
		t.Fatal("Esc did not leave the plugin heading", err)
	}
	// A server without the method: no plugin stops, so Enter never reaches it.
	var methods []string
	for _, method := range local.connection.writer.methods {
		if method != endpoint.SidebarPanelToggle {
			methods = append(methods, method)
		}
	}
	local.connection.writer.methods = methods
	for _, stop := range m.sidebarStops() {
		if stop.Kind == render.StopPanel {
			t.Fatalf("an older server got a plugin stop: %+v", stop)
		}
	}
}
