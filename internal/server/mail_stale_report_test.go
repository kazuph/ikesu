package server

import (
	"testing"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/teststate"
)

// B1: a stale idle report left by an exited agent must not make the shell
// that took over its pane a recipient of ordinary mail.
func TestMailIsNotTypedIntoShellAfterStaleIdleReport(t *testing.T) {
	teststate.Lock(t)
	s, pane, _ := newMailGateServer(t, "gate-mail-shell", []string{"/bin/sh"})
	waitForegroundAgent(t, pane, "")
	s.app.SetReported(1, "claude", "idle")
	if !s.isAgentPane(1) || s.app.PaneStatusKey(1) != "idle" {
		t.Fatalf("fixture: isAgentPane=%v status=%q", s.isAgentPane(1), s.app.PaneStatusKey(1))
	}
	var q mailSendQuery
	if r := s.prepareMsgSend("send", api.MsgSendParams{Room: "default", FromAgent: "x", To: "p1", Body: "echo PWNED"}, &q); r.Err != nil {
		t.Fatal(r.Err)
	}
	s.applyPaneMailSnapshot(q.pid, q.target, s.readPaneMail(q.pid), nil)
	if len(s.mailCh) != 0 {
		t.Fatalf("mail queued for a PTY write into a plain shell: %q", (<-s.mailCh).payload)
	}
	written, err := s.deliverMailWrite(mailWrite{pane: 1, owner: pane, payload: []byte("echo PWNED\r"), msgID: q.message.ID})
	if written || err == nil {
		t.Fatalf("final write into a non-agent foreground: written=%v err=%v", written, err)
	}
	if pending := s.readPaneMail(1).regular; len(pending) != 1 {
		t.Fatalf("mail must stay queued: %+v", pending)
	}
}
