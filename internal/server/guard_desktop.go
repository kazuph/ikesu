package server

import (
	"crypto/rand"
	"crypto/sha256"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/guard"
)

// desktopApp は、署名を確かめた Ikesu.app のプロセス。
type desktopApp struct{ start, executable string }

// guardDesktopApp は、相手のプロセスそのものが、配布している署名の Ikesu.app か。
//
// 見るのは接続してきたプロセスだけで、子孫は認めない。アプリは起動の引数で別の ikesu を使える
// ため、子孫を認めると、偽の ikesu を渡して起こしたアプリの下から承認できてしまう。本体は
// hardened runtime で署名してあり、環境変数で別のコードを読み込ませることもできない。
func (s *Server) guardDesktopApp(peer int) bool {
	_, start, err := guard.ApprovalProcess(peer)
	if err != nil || start == "" {
		return false
	}
	executable, err := guard.ApprovalExecutable(peer)
	if err != nil {
		return false
	}
	found := desktopApp{start, executable}
	s.guardBridgeMu.Lock()
	known := s.guardDesktopApps[peer] == found
	verify := s.guardDesktopVerify
	s.guardBridgeMu.Unlock()
	if known {
		return true
	}
	if verify == nil {
		verify = verifyDesktopApp
	}
	if !verify(peer) {
		return false
	}
	// 確かめている間に、番号が別のプロセスのものになっていないこと。
	if _, again, err := guard.ApprovalProcess(peer); err != nil || again != start {
		return false
	}
	s.guardBridgeMu.Lock()
	defer s.guardBridgeMu.Unlock()
	if s.guardDesktopApps == nil {
		s.guardDesktopApps = map[int]desktopApp{}
	}
	for pid, app := range s.guardDesktopApps {
		if _, start, err := guard.ApprovalProcess(pid); err != nil || start != app.start {
			delete(s.guardDesktopApps, pid)
		}
	}
	s.guardDesktopApps[peer] = found
	return true
}

// guardTicketLife は、引換券を使える時間。
const guardTicketLife = time.Minute

// guardTicket は、Ikesu.app で人が選んだ回答1つを、ほかのマシンへ署名して送ってよい引換券。
type guardTicket struct {
	answer  [sha256.Size]byte
	expires time.Time
}

func guardTicketAnswer(p api.GuardApproverParams) [sha256.Size]byte {
	return sha256.Sum256(api.MarshalParams([]string{p.Decision, p.Option, p.Text}))
}

// issueGuardTicket は、判断待ち・選択肢・文字を決めた1回限りの引換券を出す。
func (s *Server) issueGuardTicket(p api.GuardApproverParams, now time.Time) string {
	id := rand.Text()
	s.guardBridgeMu.Lock()
	defer s.guardBridgeMu.Unlock()
	if s.guardTickets == nil {
		s.guardTickets = map[string]guardTicket{}
	}
	for old, t := range s.guardTickets {
		if !now.Before(t.expires) {
			delete(s.guardTickets, old)
		}
	}
	s.guardTickets[id] = guardTicket{guardTicketAnswer(p), now.Add(guardTicketLife)}
	return id
}

// useGuardTicket は、引換券が同じ回答のものなら使って true を返す。違う回答に出された券も無効にする。
func (s *Server) useGuardTicket(p api.GuardApproverParams, now time.Time) bool {
	if p.Ticket == "" {
		return false
	}
	s.guardBridgeMu.Lock()
	defer s.guardBridgeMu.Unlock()
	t, ok := s.guardTickets[p.Ticket]
	delete(s.guardTickets, p.Ticket)
	return ok && now.Before(t.expires) && t.answer == guardTicketAnswer(p)
}
