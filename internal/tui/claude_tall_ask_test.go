package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/status"
	"github.com/kazuph/ikesu/internal/teststate"
)

// A Claude Code 2.1.346 Ask taller than the pane (a phone-width pane, a long
// question) pushes its "Ask · header" line above the visible rows. It is still
// a live question: the pane must become blocked without anyone viewing it, or
// the decision only appears when the user opens the pane (2026-12-15).
func TestClaudeTallAskDetectedWhenItsHeaderScrolledAway(t *testing.T) {
	for _, tc := range []struct {
		name, header string
		want         string
	}{
		{"ask", "Ask · 送付先", "blocked"},
		// The rescue keeps the rule's header: another dialog with the same
		// footer is not a question.
		{"not an ask", "Help · 送付先", "idle"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			teststate.Lock(t)
			a := specRuntimeApp(t)
			dir := t.TempDir()
			claude := filepath.Join(dir, "claude")
			body := []string{
				"─────────────────────────────────────────────",
				"  " + tc.header,
				"",
				"  │ どれを送りますか？",
				"  │",
			}
			for n := 1; n <= 18; n++ {
				body = append(body, fmt.Sprintf("  │ 補足 %02d: 長い質問が画面の上へ流れる", n))
			}
			body = append(body,
				"    1. 最初の案 (Recommended)",
				"       画像を送る",
				"    2. 第二案",
				"       原稿を送る",
				"  ❯ 3. Type something.",
				"",
				"  ↑/↓ to navigate · enter to submit · esc to cancel",
			)
			script := "#!/bin/sh\n" +
				"printf '" + strings.Join(body, "\\r\\n") + "'\n" +
				"read -r done\n"
			if err := os.WriteFile(claude, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			p, err := a.sup.SpawnWith(1, dir, 49, 12, nil, []string{claude})
			if err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(10 * time.Second)
			for !(p.Snapshot().ForegroundAgent == "claude" && strings.Contains(p.ScreenText(), "enter to submit")) {
				if time.Now().After(deadline) {
					t.Fatalf("foreground claude did not paint the Ask: %+v\n%s", p.Snapshot(), p.ScreenText())
				}
				p.PollProcess()
				time.Sleep(5 * time.Millisecond)
			}
			if strings.Contains(p.ScreenText(), "· 送付先") {
				t.Fatal("the fixture must scroll the header above the visible rows")
			}
			now := time.Now()
			a.detectPane(1, false, now)
			a.detectPane(1, false, now.Add(status.StartupGrace))
			if got := a.PaneAgentStatusKey(1); got != tc.want {
				t.Fatalf("unviewed tall Ask status = %q, want %q", got, tc.want)
			}
		})
	}
}

// The same for an Ask of several questions (Claude Code 2.1.347, captured
// 2026-12-15 in a 49x16 pane): the tab bar "Ask  Plan   Docs   Submit" is
// above the visible rows and the footer is "enter to select · esc to cancel".
func TestClaudeTallAskTabsDetectedWhenTheTabBarScrolledAway(t *testing.T) {
	data, err := os.ReadFile("../screenprompt/testdata/claude-ask-tabs-scrolled-detection.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, from, to, want string
	}{
		{"ask", "", "", "blocked"},
		{"not an ask", "Ask  Plan", "Help  Plan", "idle"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			teststate.Lock(t)
			a := specRuntimeApp(t)
			dir := t.TempDir()
			screen := strings.TrimRight(string(data), "\n")
			if tc.from != "" {
				screen = strings.Replace(screen, tc.from, tc.to, 1)
			}
			picture := filepath.Join(dir, "ask")
			if err := os.WriteFile(picture, []byte(strings.ReplaceAll(screen, "\n", "\r\n")), 0o600); err != nil {
				t.Fatal(err)
			}
			claude := filepath.Join(dir, "claude")
			script := "#!/bin/sh\nstty raw -echo\ncat \"$1\"\nread -r done\n"
			if err := os.WriteFile(claude, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			p, err := a.sup.SpawnWith(1, dir, 49, 12, nil, []string{claude, picture})
			if err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(10 * time.Second)
			for !(p.Snapshot().ForegroundAgent == "claude" && strings.Contains(p.ScreenText(), "esc to cancel")) {
				if time.Now().After(deadline) {
					t.Fatalf("foreground claude did not paint the Ask: %+v\n%s", p.Snapshot(), p.ScreenText())
				}
				p.PollProcess()
				time.Sleep(5 * time.Millisecond)
			}
			if strings.Contains(p.ScreenText(), "Submit") {
				t.Fatal("the fixture must scroll the tab bar above the visible rows")
			}
			now := time.Now()
			a.detectPane(1, false, now)
			a.detectPane(1, false, now.Add(status.StartupGrace))
			if got := a.PaneAgentStatusKey(1); got != tc.want {
				t.Fatalf("unviewed tall Ask status = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestClaudeAskFooter(t *testing.T) {
	for _, tc := range []struct {
		rows []string
		want bool
	}{
		{[]string{"  ↑/↓ to navigate · enter to submit · ctrl+g to edit in Vim · esc to cancel"}, true},
		{[]string{"  enter to select · esc to cancel"}, true},
		{[]string{"  ←/→ to switch · enter to select · esc to cancel", ""}, true},
		{[]string{"  space to toggle · esc to cancel"}, true},
		{[]string{"  enter to submit · ctrl+g to edit in Vim · esc", "  to cancel"}, true},
		{[]string{"  enter to submit · ctrl+g to edit in", "  vim · esc to cancel"}, true},
		{[]string{"  enter to select · esc to cancel", "", " ↑ 7 more lines", ""}, true},
		{[]string{"  esc to cancel"}, true},
		{[]string{"  press esc to cancel"}, false},
		{[]string{"  enter to select · esc to cancel", "❯ next prompt"}, false},
		{[]string{"  The note says enter to select · esc to cancel.", ""}, false},
	} {
		if got := claudeAskFooter(tc.rows); got != tc.want {
			t.Errorf("%q = %v, want %v", tc.rows, got, tc.want)
		}
	}
}
