package server

import (
	"github.com/kazuph/ikesu/internal/endpoint"
	"github.com/kazuph/ikesu/internal/tui"
)

// inputOrderLimit bounds remembered display clients; beyond it only clients
// with a live connection are kept.
const inputOrderLimit = 256

// inputClient is what the server remembers of one display client's keys.
type inputClient struct {
	last   uint64      // the last key processed
	conn   *clientConn // its latest connection, nil once that ended
	resume tui.InputResume
}

// inputClientTransfer carries an inputClient to the next server.
type inputClientTransfer struct {
	Last   uint64
	Resume tui.InputResume
}

// admitOrderedInput runs on the app loop. A client with InputOrderMethod
// numbers its keys across reconnects; a key numbered at or below the last
// one processed for that client comes from a retired connection and is
// dropped, so its keys reach the panes at most once and in order
// (docs/formal/endpoint-supervisor, InputsInOrder).
func (s *Server) admitOrderedInput(c *clientConn, sequence uint64) bool {
	if c.inputClient == "" || sequence == 0 {
		return true
	}
	known := s.inputOrder[c.inputClient]
	if known != nil && sequence <= known.last {
		return false
	}
	if known == nil {
		known = s.rememberInputClient(c)
	}
	known.last = sequence
	return true
}

func (s *Server) rememberInputClient(c *clientConn) *inputClient {
	if s.inputOrder == nil {
		s.inputOrder = map[string]*inputClient{}
	}
	if len(s.inputOrder) >= inputOrderLimit {
		live := map[string]bool{}
		s.mu.Lock()
		for other := range s.clients {
			live[other.inputClient] = true
		}
		s.mu.Unlock()
		for client := range s.inputOrder {
			if !live[client] {
				delete(s.inputOrder, client)
			}
		}
	}
	known := &inputClient{conn: c}
	s.inputOrder[c.inputClient] = known
	return known
}

// attachInputClient runs on the app loop while c's viewer is set up. It
// continues the client's view where its keys stopped and tells it which key
// was the last. The client may send the later ones again only if they reach
// the same pane they were typed for.
func (s *Server) attachInputClient(c *clientConn, hello clientMsg, resumes bool) {
	c.inputClient = hello.InputClient
	known := s.inputOrder[c.inputClient]
	if !resumes || known == nil {
		c.viewer.RestoreSelection(s.app, hello.Selection)
		c.viewer.RecordInput(s.app, hello.InputSequence)
		if known == nil {
			known = s.rememberInputClient(c)
			known.last = hello.InputSequence
		}
		known.conn = c
		if resumes {
			c.post(clientMsg{Type: endpoint.InputResumeMethod})
		}
		return
	}
	s.captureInputClient(known)
	c.viewer.RestoreSelection(s.app, known.resume.Selection)
	c.viewer.RecordInput(s.app, known.last)
	c.post(clientMsg{Type: endpoint.InputResumeMethod, InputSequence: known.last,
		InputResume: known.resume.Continues(c.viewer.CaptureInputResume(s.app))})
	known.conn = c
}

// captureInputClient refreshes the view of a client that is still connected.
func (s *Server) captureInputClient(known *inputClient) {
	if known.conn != nil && known.conn.viewer != nil {
		known.resume = known.conn.viewer.CaptureInputResume(s.app)
	}
}

// retireInputClient runs on the app loop when c ended.
func (s *Server) retireInputClient(c *clientConn) {
	if c.inputClient == "" || c.viewer == nil {
		return
	}
	resume := c.viewer.CaptureInputResume(s.app)
	if known := s.inputOrder[c.inputClient]; known != nil && known.conn == c {
		known.resume, known.conn = resume, nil
	}
}

// settleInputClients delivers the keys viewers still hold and records every
// client's view. It runs on the app loop before the panes are paused; no key
// is processed between it and the transfer.
func (s *Server) settleInputClients() {
	for _, known := range s.inputOrder {
		s.captureInputClient(known)
	}
}

func (s *Server) inputClientTransfers() map[string]inputClientTransfer {
	transfers := make(map[string]inputClientTransfer, len(s.inputOrder))
	for client, known := range s.inputOrder {
		transfers[client] = inputClientTransfer{Last: known.last, Resume: known.resume}
	}
	return transfers
}

func (s *Server) restoreInputClients(transfers map[string]inputClientTransfer) {
	s.inputOrder = make(map[string]*inputClient, len(transfers))
	for client, transfer := range transfers {
		s.inputOrder[client] = &inputClient{last: transfer.Last, resume: transfer.Resume}
	}
}
