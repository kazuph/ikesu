package server

import "github.com/kazuph/ikesu/internal/endpoint"

// inputOrderLimit bounds remembered display clients; beyond it only clients
// with a live connection are kept.
const inputOrderLimit = 256

// admitOrderedInput runs on the app loop. A client with InputOrderMethod
// numbers its keys across reconnects; a key numbered at or below the last
// one processed for that client comes from a retired connection and is
// dropped, so its keys reach the panes at most once and in order
// (docs/formal/endpoint-supervisor, InputsInOrder).
func (s *Server) admitOrderedInput(c *clientConn, m clientMsg) bool {
	numbered := c.inputClient != "" && m.InputSequence != 0
	if numbered {
		if last, ok := s.inputOrder[c.inputClient]; ok && m.InputSequence <= last {
			c.viewer.RecordProcessed(s.app, m.InputSequence)
			return false
		}
	}
	if m.InputTarget != nil {
		// Typed for a view of an earlier connection. After one that cannot be
		// delivered, the later ones would arrive as a text with a hole.
		target := c.viewer.InputTarget(s.app)
		if c.inputRefused || target == nil || *target != *m.InputTarget {
			if !c.inputRefused {
				c.inputRefused = true
				c.post(clientMsg{Type: endpoint.InputResumeMethod, Reason: "refused"})
			}
			// Not remembered as processed: if the client is lost before it
			// reads this, it sends the key again and is told again.
			c.viewer.RecordProcessed(s.app, m.InputSequence)
			return false
		}
	}
	if numbered {
		s.rememberInput(c.inputClient, m.InputSequence)
	}
	return true
}

func (s *Server) rememberInput(client string, sequence uint64) {
	if s.inputOrder == nil {
		s.inputOrder = map[string]uint64{}
	}
	if _, known := s.inputOrder[client]; !known && len(s.inputOrder) >= inputOrderLimit {
		live := map[string]bool{}
		s.mu.Lock()
		for other := range s.clients {
			live[other.inputClient] = true
		}
		s.mu.Unlock()
		for other := range s.inputOrder {
			if !live[other] {
				delete(s.inputOrder, other)
			}
		}
	}
	s.inputOrder[client] = sequence
}

// attachInputClient runs on the app loop while c's viewer is set up. It tells
// a client with InputResumeMethod the last of its keys this server or its
// predecessors processed, or that it does not know.
func (s *Server) attachInputClient(c *clientConn, hello clientMsg, resumes bool) {
	c.inputClient = hello.InputClient
	last, known := s.inputOrder[c.inputClient]
	if !known {
		last = hello.InputSequence
		s.rememberInput(c.inputClient, last)
	}
	if !resumes {
		c.viewer.RecordInput(s.app, hello.InputSequence)
		return
	}
	c.viewer.RecordInput(s.app, last)
	c.post(clientMsg{Type: endpoint.InputResumeMethod, InputSequence: last, InputResume: known})
}

// settleInput runs on the app loop right before the panes are paused for a
// handoff: keys the viewers hold are delivered, and a client whose last key
// came only in part is forgotten, so that it asks its user to look.
func (s *Server) settleInput() {
	for _, c := range s.displayClients() {
		if c.viewer == nil || c.inputClient == "" {
			continue
		}
		c.viewer.InputTarget(s.app)
		if c.viewer.InputPending() {
			delete(s.inputOrder, c.inputClient)
		}
	}
}
