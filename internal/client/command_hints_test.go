package client

import (
	"encoding/base64"
	"strings"
	"testing"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/kazuph/ikesu/internal/config"
	"github.com/kazuph/ikesu/internal/input"
	"github.com/kazuph/ikesu/internal/render"
)

func superEvent(kind input.Kind) input.Event {
	raw := "\x1b[57444;9u"
	if kind == input.KindKeyRelease {
		raw = "\x1b[57444;9:3u"
	}
	return input.Event{Kind: kind, Key: uv.Key{Code: uv.KeyLeftSuper, Mod: uv.ModSuper}, Raw: []byte(raw)}
}

func hintKeys(t *testing.T, m *machineClient, keys string) {
	t.Helper()
	c, err := config.Decode([]byte("[keys]\n" + keys))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range m.endpoints {
		e.snapshot.SidebarConfig = c
	}
}

const clientCmdKeys = "switch_workspace='cmd+1..9'\nnext_workspace='cmd+j'\nprevious_workspace='cmd+k'\n"

// With several machines the client draws the hints: ⌘1… on the active
// machine's spaces, ⌘J / ⌘K on the stops they move to. The ⌘ press reaches
// no machine, and its release or another key ends the hints.
func TestComposedSidebarShowsCommandHints(t *testing.T) {
	t.Parallel()
	m := pluginFixture(t)
	hintKeys(t, m, clientCmdKeys)
	local, mini := m.endpoints["local"], m.endpoints["mini"]
	local.snapshot.State.Active = 1
	if err := m.input(superEvent(input.KindKey)); err != nil {
		t.Fatal(err)
	}
	if !m.commandHeld {
		t.Fatal("the ⌘ press was not taken")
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
		if len(queued(e, "input")) != 0 {
			t.Fatal("the ⌘ press reached a machine")
		}
	}
	// What the composed sidebar shows.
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
	text := strings.Join(lines, "\n")
	t.Logf("composed sidebar while ⌘ is held:\n%s", text)
	for _, label := range []string{" ⌘1 ⌘K ", " ⌘2 ", " ⌘J "} {
		if !strings.Contains(text, label) {
			t.Fatalf("%q not drawn:\n%s", label, text)
		}
	}
	if err := m.input(superEvent(input.KindKeyRelease)); err != nil {
		t.Fatal(err)
	}
	if m.commandHeld || m.sidebar.CommandHints != nil {
		t.Fatal("the release did not end the hints")
	}
	if err := m.input(superEvent(input.KindKey)); err != nil {
		t.Fatal(err)
	}
	if err := m.input(headingKey('x')); err != nil {
		t.Fatal(err)
	}
	if m.commandHeld || m.sidebar.CommandHints != nil {
		t.Fatal("another key did not end the hints")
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
	if err := m.input(superEvent(input.KindKey)); err != nil {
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
	if err := m.input(superEvent(input.KindKey)); err != nil {
		t.Fatal(err)
	}
	if len(m.sidebar.CommandHints) != 0 || m.koiInput.CommandHints != nil {
		t.Fatalf("hints for keys without ⌘: %+v", m.sidebar.CommandHints)
	}
}

// One machine without HQ: the server draws the sidebar, so it gets the ⌘
// press and release, and the client draws nothing of its own.
func TestSingleMachineForwardsCommandKey(t *testing.T) {
	t.Parallel()
	m := pluginFixture(t)
	hintKeys(t, m, clientCmdKeys)
	delete(m.endpoints, "mini")
	m.order = []string{"local"}
	local := m.endpoints["local"]
	for _, kind := range []input.Kind{input.KindKey, input.KindKeyRelease} {
		if err := m.input(superEvent(kind)); err != nil {
			t.Fatal(err)
		}
	}
	sent := queued(local, "input")
	if len(sent) != 2 {
		t.Fatalf("forwarded %d inputs, want press and release", len(sent))
	}
	for i, want := range []string{"\x1b[57444;9u", "\x1b[57444;9:3u"} {
		if got, _ := base64.StdEncoding.DecodeString(sent[i].Data); string(got) != want {
			t.Fatalf("input %d = %q, want %q", i, got, want)
		}
	}
	if len(m.sidebar.CommandHints) != 0 {
		t.Fatal("the client drew hints over the server's sidebar")
	}
}
