package server

import (
	"testing"

	"github.com/kazuph/ikesu/internal/teststate"
)

// A child agent reports its own label ("sol-moss2", "Astra"). That label is
// not an agent kind, so the pane's detected agent keeps its screen rules;
// otherwise a Codex question in a child pane is never read (2026-12-15).
func TestScreenAgentKindKeepsDetectedAgentForChildLabels(t *testing.T) {
	teststate.Lock(t)
	s := newTestServer(t, "kind")
	for _, tc := range []struct{ reported, detected, want string }{
		{"", "codex", "codex"},
		{"sol-moss2", "codex", "codex"},
		{"Astra", "codex", "codex"},
		{"claude", "", "claude"},
		{"agy", "codex", "agy"},
	} {
		if tc.reported != "" {
			s.app.SetReported(1, tc.reported, "blocked")
		}
		if got := s.screenAgentKind(1, tc.detected); got != tc.want {
			t.Errorf("reported %q, detected %q: got %q, want %q", tc.reported, tc.detected, got, tc.want)
		}
	}
}
