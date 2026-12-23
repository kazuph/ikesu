package server

import (
	"crypto/rand"
	"time"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/latency"
)

// desktopConn は、API の接続1本の相手が Ikesu.app と確かめられたか。
//
// 相手のプロセスは、要求を書いた後で exec して別の実行ファイルに替われる（番号も開始時刻も
// 変わらない）。要求が届いてから署名を見るだけでは、書いた後でアプリに替わったものと見分けられ
// ない。そこで、先に署名を確かめてから合言葉を返し、同じ接続で合言葉を付けて届いた要求だけを、
// アプリからのものと見なす。合言葉を読めるのは、確かめた後のプロセスだけになる。
type desktopConn struct{ proof string }

// hello は、accept したときから替わっていない相手の署名を確かめて、合言葉を返す（違えば空）。
// codesign を待つので、アプリのループの外で呼ぶ。
func (c *desktopConn) hello(accepted latency.PeerIdentity, current func() latency.PeerIdentity, verify func(pid int) bool) string {
	c.proof = ""
	if verify == nil {
		verify = verifyDesktopApp
	}
	// 世代（pidversion）は exec のたびに変わる。確かめる前後で同じなら、確かめたのはこの相手。
	if accepted.PID <= 1 || accepted.Version == 0 || current() != accepted || !verify(accepted.PID) || current() != accepted {
		return ""
	}
	c.proof = rand.Text()
	return c.proof
}

// shows は、要求がこの接続の合言葉を付けているか。
func (c *desktopConn) shows(req *api.Request) bool {
	return req.PeerPID > 1 && c.proof != "" && req.Proof == c.proof
}

// guardTicketLife は、引換券を使える時間。
const guardTicketLife = time.Minute

// guardTicket は、Ikesu.app で人が選んだ回答1つを、ほかのマシンへ署名して送ってよい引換券。
type guardTicket struct {
	decision, option, text string
	expires                time.Time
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
	s.guardTickets[id] = guardTicket{p.Decision, p.Option, p.Text, now.Add(guardTicketLife)}
	return id
}

// useGuardTicket は、引換券が同じ判断待ちと選択肢のものなら使って、署名してよい文字を返す。違う
// 回答に出された券も無効にする。文字は券に持たせたものを使う（コマンドの引数を通った文字は、
// macOS が濁点などを分けた形に変えるので、比べない）。
func (s *Server) useGuardTicket(p api.GuardApproverParams, now time.Time) (string, bool) {
	s.guardBridgeMu.Lock()
	defer s.guardBridgeMu.Unlock()
	t, ok := s.guardTickets[p.Ticket]
	delete(s.guardTickets, p.Ticket)
	if !ok || !now.Before(t.expires) || t.decision != p.Decision || t.option != p.Option {
		return "", false
	}
	return t.text, true
}
