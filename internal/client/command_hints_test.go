package client

import (
	"strings"
	"testing"
	"time"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/kazuph/ikesu/internal/config"
	"github.com/kazuph/ikesu/internal/endpoint"
	"github.com/kazuph/ikesu/internal/input"
	"github.com/kazuph/ikesu/internal/render"
)

// hintsEvent is Ikesu.app's request: ⌘ alone held a moment (on) or its end.
func hintsEvent(on bool) input.Event {
	raw := "\x1b_ikesu;command-hints=0\x1b\\"
	if on {
		raw = "\x1b_ikesu;command-hints=1\x1b\\"
	}
	return input.Event{Kind: input.KindUnknown, Raw: []byte(raw)}
}

// physicalSuper is the ⌘ key itself, as a terminal reporting every key sends it.
func physicalSuper() input.Event {
	return input.Event{Kind: input.KindKey, Key: uv.Key{Code: uv.KeyLeftSuper, Mod: uv.ModSuper}, Raw: []byte("\x1b[57444;9u")}
}

func machineKeys(t *testing.T, e *managedEndpoint, keys string) {
	t.Helper()
	c, err := config.Decode([]byte("[keys]\n" + keys))
	if err != nil {
		t.Fatal(err)
	}
	e.snapshot.SidebarConfig = c
}

func hintKeys(t *testing.T, m *machineClient, keys string) {
	t.Helper()
	for _, e := range m.endpoints {
		machineKeys(t, e, keys)
	}
}

const clientCmdKeys = "switch_workspace='cmd+1..9'\nnext_workspace='cmd+j'\nprevious_workspace='cmd+k'\n"

func composedSidebar(m *machineClient) string {
	frame := m.composer.ComposeClient(m.koiInput, &m.sidebar, "", false).Frame
	area := m.koiInput.State.SidebarArea()
	var lines []string
	for y := area.Y; y < area.Y+area.H; y++ {
		var b strings.Builder
		for x := area.X; x < area.X+area.W; x++ {
			if c := frame.Cell(x, y); c != nil && c.Width > 0 {
				b.WriteString(c.Content)
			}
		}
		lines = append(lines, strings.TrimRight(b.String(), " "))
	}
	return strings.Join(lines, "\n")
}

// With several machines the client draws the hints: ⌘1… on the active
// machine's spaces, ⌘J / ⌘K on the stops they move to. The request reaches
// no machine, and its end or another key ends the hints.
func TestComposedSidebarShowsCommandHints(t *testing.T) {
	t.Parallel()
	m := pluginFixture(t)
	hintKeys(t, m, clientCmdKeys)
	local, mini := m.endpoints["local"], m.endpoints["mini"]
	local.snapshot.State.Active = 1
	if err := m.input(hintsEvent(true)); err != nil {
		t.Fatal(err)
	}
	ws := local.snapshot.State.Workspaces
	stop := func(i int) render.SidebarStop {
		return render.SidebarStop{Kind: render.StopWorkspace, Machine: "local", Workspace: ws[i].ID}
	}
	hints := m.sidebar.CommandHints
	// stops: [local spaces heading, local 0, local 1 (active), mini heading, mini 0, mini 1, local plugin]
	if hints[stop(0)] != "⌘1 ⌘K" || hints[stop(1)] != "⌘2" || hints[render.SidebarStop{Kind: render.StopMachine, Machine: "mini"}] != "⌘J" {
		t.Fatalf("hints = %+v", hints)
	}
	if hints[render.SidebarStop{Kind: render.StopWorkspace, Machine: "mini", Workspace: mini.snapshot.State.Workspaces[0].ID}] != "" {
		t.Fatal("another machine's space got the active machine's digit")
	}
	for _, e := range m.endpoints {
		if len(queued(e, "input"))+len(queued(e, endpoint.CommandHints)) != 0 {
			t.Fatal("the request reached a machine")
		}
	}
	text := composedSidebar(m)
	t.Logf("composed sidebar while ⌘ is held:\n%s", text)
	for _, label := range []string{" ⌘1 ⌘K ", " ⌘2 ", " ⌘J "} {
		if !strings.Contains(text, label) {
			t.Fatalf("%q not drawn:\n%s", label, text)
		}
	}
	if err := m.input(hintsEvent(false)); err != nil {
		t.Fatal(err)
	}
	if m.sidebar.CommandHints != nil {
		t.Fatal("the end of the hold did not end the hints")
	}
	if err := m.input(hintsEvent(true)); err != nil {
		t.Fatal(err)
	}
	if err := m.input(headingKey('x')); err != nil {
		t.Fatal(err)
	}
	if m.sidebar.CommandHints != nil {
		t.Fatal("another key did not end the hints")
	}
}

// A physical ⌘ key is not the request: it shows nothing and is not taken.
func TestPhysicalSuperShowsNoHints(t *testing.T) {
	t.Parallel()
	m := pluginFixture(t)
	hintKeys(t, m, clientCmdKeys)
	if err := m.input(physicalSuper()); err != nil {
		t.Fatal(err)
	}
	if m.sidebar.CommandHints != nil {
		t.Fatalf("a physical ⌘ showed hints: %+v", m.sidebar.CommandHints)
	}
}

// ⌘K from the first stop wraps to the last, a plugin heading: its hint goes
// to the panel the composed view draws.
func TestComposedCommandHintOnPluginHeading(t *testing.T) {
	t.Parallel()
	m := pluginFixture(t)
	hintKeys(t, m, clientCmdKeys)
	stops := m.sidebarStops()
	m.headingFocus = &stops[0]
	if err := m.input(hintsEvent(true)); err != nil {
		t.Fatal(err)
	}
	if in := m.koiInput; in.CommandHints == nil || in.CommandHints.Panels["local-usage.5m.sh"] != "⌘K" {
		t.Fatalf("plugin hint = %+v", in.CommandHints)
	}
}

// Keys not typed with ⌘ are not shown.
func TestComposedCommandHintsOnlyForCommandKeys(t *testing.T) {
	t.Parallel()
	m := pluginFixture(t)
	hintKeys(t, m, "switch_workspace='ctrl+1..9'\nnext_workspace='alt+j'\nprevious_workspace='prefix+k'\n")
	if err := m.input(hintsEvent(true)); err != nil {
		t.Fatal(err)
	}
	if len(m.sidebar.CommandHints) != 0 || m.koiInput.CommandHints != nil {
		t.Fatalf("hints for keys without ⌘: %+v", m.sidebar.CommandHints)
	}
}

// A hint shows what the key does: a ⌘J the active machine runs as its own
// command is not drawn as the cycle, a ⌘1 the client takes as the cycle is
// not drawn as a digit, and while the server holds a plugin heading (it
// takes the next cycle key) no client cycle hint is drawn.
func TestComposedCommandHintsFollowTheDispatch(t *testing.T) {
	t.Parallel()
	t.Run("active command", func(t *testing.T) {
		t.Parallel()
		m := pluginFixture(t)
		hintKeys(t, m, clientCmdKeys)
		machineKeys(t, m.endpoints["local"], clientCmdKeys+"[[keys.command]]\nkey='cmd+j'\ntype='shell'\ncommand='true'\n")
		if err := m.input(hintsEvent(true)); err != nil {
			t.Fatal(err)
		}
		for stop, label := range m.sidebar.CommandHints {
			if strings.Contains(label, "⌘J") {
				t.Fatalf("⌘J drawn on %+v though the active machine runs its command", stop)
			}
		}
	})
	t.Run("cycle on a digit", func(t *testing.T) {
		t.Parallel()
		m := pluginFixture(t)
		hintKeys(t, m, clientCmdKeys)
		machineKeys(t, m.endpoints["local"], "switch_workspace='cmd+1..9'\nnext_workspace='cmd+2'\nprevious_workspace='cmd+k'\n")
		if err := m.input(hintsEvent(true)); err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, label := range m.sidebar.CommandHints {
			n += strings.Count(label, "⌘2")
		}
		if n != 1 {
			t.Fatalf("⌘2 drawn %d times: %+v", n, m.sidebar.CommandHints)
		}
	})
	t.Run("server plugin focus", func(t *testing.T) {
		t.Parallel()
		m := pluginFixture(t)
		hintKeys(t, m, clientCmdKeys)
		m.endpoints["local"].snapshot.PanelKeyFocus = "local-usage.5m.sh"
		if err := m.input(hintsEvent(true)); err != nil {
			t.Fatal(err)
		}
		for stop, label := range m.sidebar.CommandHints {
			if strings.Contains(label, "⌘J") || strings.Contains(label, "⌘K") {
				t.Fatalf("cycle hint %q on %+v while the server holds the focus", label, stop)
			}
		}
	})
}

// One machine without HQ: the server draws the sidebar. A server that knows
// the hints gets a command_hints message (never the raw request) on that
// connection, start and end; an older one gets nothing.
func TestSingleMachineTellsServerCommandHints(t *testing.T) {
	t.Parallel()
	for _, supported := range []bool{true, false} {
		m := pluginFixture(t)
		hintKeys(t, m, clientCmdKeys)
		delete(m.endpoints, "mini")
		m.order = []string{"local"}
		local := m.endpoints["local"]
		if !supported {
			var methods []string
			for _, method := range local.connection.writer.methods {
				if method != endpoint.CommandHints {
					methods = append(methods, method)
				}
			}
			local.connection.writer.methods = methods
		}
		for _, on := range []bool{true, false} {
			if err := m.input(hintsEvent(on)); err != nil {
				t.Fatal(err)
			}
		}
		if n := len(queued(local, "input")); n != 0 {
			t.Fatalf("supported=%v: the raw request was forwarded as input (%d)", supported, n)
		}
		sent := queued(local, endpoint.CommandHints)
		if !supported {
			if len(sent) != 0 {
				t.Fatalf("an older server got %+v", sent)
			}
			continue
		}
		if len(sent) != 2 || sent[0].CommandHeld == nil || !*sent[0].CommandHeld || sent[1].CommandHeld == nil || *sent[1].CommandHeld {
			t.Fatalf("command_hints sent %+v", sent)
		}
		if len(m.sidebar.CommandHints) != 0 {
			t.Fatal("the client drew hints over the server's sidebar")
		}
	}
}

// The end goes to the machine that got the start, even when the layout
// changed in between, and a key the client takes itself ends it there too.
func TestCommandHintsEndWhereTheyStarted(t *testing.T) {
	t.Parallel()
	m := pluginFixture(t)
	hintKeys(t, m, clientCmdKeys)
	local, mini := m.endpoints["local"], m.endpoints["mini"]
	delete(m.endpoints, "mini")
	m.order = []string{"local"}
	if err := m.input(hintsEvent(true)); err != nil {
		t.Fatal(err)
	}
	// A second machine joins while ⌘ is held: the sidebar is now the client's.
	m.endpoints["mini"], m.order = mini, []string{"local", "mini"}
	if err := m.input(hintsEvent(false)); err != nil {
		t.Fatal(err)
	}
	sent := queued(local, endpoint.CommandHints)
	if len(sent) != 2 || *sent[1].CommandHeld {
		t.Fatalf("the end did not reach the machine that got the start: %+v", sent)
	}
	// One machine again; this time a key the client takes (⌘J moving along
	// several machines is not one, so use a search key) ends it.
	delete(m.endpoints, "mini")
	m.order = []string{"local"}
	if err := m.input(hintsEvent(true)); err != nil {
		t.Fatal(err)
	}
	if err := m.input(input.Event{Kind: input.KindMouseClick, Mouse: uv.Mouse{X: 200, Y: 200, Button: uv.MouseLeft}}); err != nil {
		t.Fatal(err)
	}
	if sent := queued(local, endpoint.CommandHints); len(sent) != 4 || *sent[3].CommandHeld {
		t.Fatalf("a click did not end the server's hints: %+v", sent)
	}
}

// A hold whose end never arrives ends by itself.
func TestComposedCommandHintsExpire(t *testing.T) {
	t.Parallel()
	m := pluginFixture(t)
	hintKeys(t, m, clientCmdKeys)
	if err := m.input(hintsEvent(true)); err != nil {
		t.Fatal(err)
	}
	if m.nextDeadline().IsZero() {
		t.Fatal("no deadline for the hints")
	}
	m.advance(time.Now().Add(commandHintsTTL + time.Second))
	if err := m.paint(); err != nil {
		t.Fatal(err)
	}
	if m.sidebar.CommandHints != nil {
		t.Fatal("hints outlived their time")
	}
}

// cycleHints counts the ⌘J and ⌘K hints drawn.
func cycleHints(m *machineClient) (j, k int) {
	for _, label := range m.sidebar.CommandHints {
		j += strings.Count(label, "⌘J")
		k += strings.Count(label, "⌘K")
	}
	if in := m.koiInput.CommandHints; in != nil {
		for _, label := range in.Panels {
			j += strings.Count(label, "⌘J")
			k += strings.Count(label, "⌘K")
		}
	}
	return j, k
}

// ⌘J/⌘K hints show only when the client itself would move with the key:
// not while the active machine cannot confirm input (no receipts, input not
// yet processed), and no hint at all while a prefix waits on the active
// machine or the space search takes the keys.
func TestCommandHintsOnlyWhenTheClientCycles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		set    func(m *machineClient)
		cycle  bool
		digits bool
	}{
		{"normal", func(*machineClient) {}, true, true},
		{"no receipts", func(m *machineClient) {
			mini := m.endpoints["mini"]
			var methods []string
			for _, method := range mini.connection.writer.methods {
				if method != "input_receipt" {
					methods = append(methods, method)
				}
			}
			mini.connection.writer.methods = methods
		}, false, true},
		{"input pending", func(m *machineClient) {
			m.endpoints["mini"].connection.sentInput = 3
		}, false, true},
		{"prefix", func(m *machineClient) { m.endpoints["mini"].snapshot.Prefix = true }, false, false},
		{"search", func(m *machineClient) { m.search = &workspaceSearch{} }, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := pluginFixture(t)
			hintKeys(t, m, clientCmdKeys)
			m.active = "mini"
			tc.set(m)
			if err := m.input(hintsEvent(true)); err != nil {
				t.Fatal(err)
			}
			j, k := cycleHints(m)
			if (j+k > 0) != tc.cycle {
				t.Fatalf("cycle hints ⌘J %d ⌘K %d, want shown=%v", j, k, tc.cycle)
			}
			digits := 0
			for _, label := range m.sidebar.CommandHints {
				digits += strings.Count(label, "⌘1")
			}
			if (digits > 0) != tc.digits {
				t.Fatalf("digit hints %d, want shown=%v: %+v", digits, tc.digits, m.sidebar.CommandHints)
			}
		})
	}
}

// Another machine's keys decide what it does with them: with mini active,
// a ⌘J mini runs as its own command (or as its prefix) is not drawn as the
// cycle, while ⌘K, which mini leaves alone, still is.
func TestCommandHintsFollowTheActiveMachinesKeys(t *testing.T) {
	t.Parallel()
	for name, keys := range map[string]string{
		"command": clientCmdKeys + "[[keys.command]]\nkey='cmd+j'\ntype='shell'\ncommand='true'\n",
		"prefix":  "prefix='cmd+j'\n" + clientCmdKeys,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := pluginFixture(t)
			hintKeys(t, m, clientCmdKeys)
			machineKeys(t, m.endpoints["mini"], keys)
			m.active = "mini"
			if err := m.input(hintsEvent(true)); err != nil {
				t.Fatal(err)
			}
			if j, k := cycleHints(m); j != 0 || k == 0 {
				t.Fatalf("⌘J %d (want 0) ⌘K %d (want some)", j, k)
			}
		})
	}
}

// A physical ⌘ (sent when a pane asks for every key) does not leave a
// heading ⌘J rests on, so the next ⌘J still moves on from it.
func TestPhysicalSuperKeepsTheHeading(t *testing.T) {
	t.Parallel()
	m := pluginFixture(t)
	hintKeys(t, m, clientCmdKeys)
	stops := m.sidebarStops()
	m.headingFocus = &stops[0]
	for _, ev := range []input.Event{physicalSuper(), {Kind: input.KindKeyRelease, Key: uv.Key{Code: uv.KeyLeftSuper, Mod: uv.ModSuper}, Raw: []byte("\x1b[57444;9:3u")}} {
		if err := m.input(ev); err != nil {
			t.Fatal(err)
		}
	}
	if m.headingFocus == nil || *m.headingFocus != stops[0] {
		t.Fatalf("a physical ⌘ left the heading: %+v", m.headingFocus)
	}
}
