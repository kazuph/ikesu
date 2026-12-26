package server

import (
	"github.com/kazuph/ikesu/internal/benchstage"
	"github.com/kazuph/ikesu/internal/endpoint"
)

func (s *Server) viewerInput(c *clientConn, m clientMsg) {
	defer benchstage.Span("server.input")()
	data, err := decode64(m.Data)
	if err != nil {
		data = nil
	}
	receipts := endpoint.Allows(c.available, endpoint.InputReceiptGeneration, s.endpointPeer.Methods, "input_receipt")
	// One app-loop step admits and applies the key, so a key from another
	// connection of the same client cannot slip in between.
	s.app.Do(func() {
		if !s.admitOrderedInput(c, m.InputSequence) {
			if receipts {
				c.viewer.RecordProcessed(s.app, m.InputSequence)
			}
			return
		}
		if m.EndPrefix && c.viewer != nil {
			c.viewer.EndPrefix(s.app)
		}
		if len(data) > 0 {
			s.mu.Lock()
			s.client = c
			s.lastUse++
			c.lastUse = s.lastUse
			s.mu.Unlock()
			if m.Type == "paste" {
				c.viewer.Paste(s.app, string(data))
			} else if m.ViewAction != "" {
				c.viewer.InputAction(s.app, data, m.SidebarJobs, m.ViewAction, m.ActionIndex)
			} else {
				c.viewer.InputWithSidebarPanel(s.app, data, m.SidebarJobs)
			}
		}
		if receipts {
			c.viewer.RecordInput(s.app, m.InputSequence)
		}
	})
}
