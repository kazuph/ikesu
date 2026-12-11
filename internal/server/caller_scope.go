package server

import (
	"strings"

	"github.com/kazuph/ikesu/internal/api"
)

const targetRequiredMessage = "cannot tell which pane called this command; run it inside an ikesu pane or pass --workspace/--pane"

// callerScope resolves the calling pane, workspace index, and tab index for an
// API request without falling back to the UI's active space or focused pane.
// Process ancestry (PeerPID) takes precedence over the request envelope's
// caller_pane_id.
func (s *Server) callerScope(req *api.Request) (pane, wsIdx, tabIdx int, err *api.Error) {
	if req != nil {
		if req.PeerPID > 0 {
			if pid := s.paneForProcess(req.PeerPID); pid > 0 {
				if p, wi, ti, ok := s.findPane(fmtPaneID(pid)); ok {
					return p, wi, ti, nil
				}
			}
		}
		if ref := strings.TrimSpace(req.CallerPaneID); ref != "" {
			if p, wi, ti, ok := s.findPane(ref); ok {
				return p, wi, ti, nil
			}
		}
	}
	return 0, -1, -1, &api.Error{Code: api.ErrTargetRequired, Message: targetRequiredMessage}
}
