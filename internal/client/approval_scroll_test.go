package client

import (
	"strings"
	"testing"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/input"
)

// A long approval does not fit the pane: the mouse wheel and PgDn/PgUp move
// it, stop at the last full page, and the footer with the options is reachable.
func TestApprovalScrollsWithWheelAndKeys(t *testing.T) {
	h := newRightMachineHarness(t)
	m, e := h.m, h.m.endpoints["local"]
	d := reviewApproval()
	body := strings.Repeat("long reason line that wraps inside the approval dialog. ", 120)
	h.api("local", api.MethodDecisionCreate, api.DecisionCreateParams{Kind: d.Kind, Title: "scroll", Body: &body, Origin: d.Origin, Options: d.Options, AllowText: true})
	h.until("approval drawn", func() bool { return e.guardApproval.current() != nil && m.regions.ApprovalRect.W > 0 })
	maxScroll := m.regions.ApprovalMaxScroll
	if maxScroll <= 0 {
		t.Fatalf("approval fits; test needs overflow (max=%d)", maxScroll)
	}
	wheel := func(b uv.MouseButton) {
		t.Helper()
		r := m.regions.ApprovalRect
		if err := m.input(input.Event{Kind: input.KindMouseWheel, Mouse: uv.Mouse{X: r.X + 2, Y: r.Y + 2, Button: b}}); err != nil {
			t.Fatal(err)
		}
	}
	wheel(uv.MouseWheelDown)
	if got := m.regions.ApprovalScroll; got != min(3, maxScroll) {
		t.Fatalf("after one wheel down: scroll=%d", got)
	}
	for range maxScroll {
		wheel(uv.MouseWheelDown)
	}
	if got := m.regions.ApprovalScroll; got != maxScroll {
		t.Fatalf("wheel past the end: scroll=%d want %d", got, maxScroll)
	}
	// One wheel up after overshooting moves back at once (the position is kept at the end).
	wheel(uv.MouseWheelUp)
	if got := m.regions.ApprovalScroll; got != max(0, maxScroll-3) {
		t.Fatalf("wheel up from the end: scroll=%d", got)
	}
	key := func(code rune) {
		t.Helper()
		if err := m.input(input.Event{Kind: input.KindKey, Key: uv.Key{Code: code}}); err != nil {
			t.Fatal(err)
		}
	}
	key(uv.KeyHome)
	if got := m.regions.ApprovalScroll; got != 0 {
		t.Fatalf("home: scroll=%d", got)
	}
	key(uv.KeyEnd)
	if got := m.regions.ApprovalScroll; got != maxScroll {
		t.Fatalf("end: scroll=%d want %d", got, maxScroll)
	}
	for range maxScroll {
		key(uv.KeyPgDown)
	}
	key(uv.KeyPgUp)
	if got := m.regions.ApprovalScroll; got != max(0, maxScroll-5) {
		t.Fatalf("pgup after pgdn past the end: scroll=%d", got)
	}
	if e.guardApproval.current() == nil {
		t.Fatal("scrolling closed the approval")
	}
}
