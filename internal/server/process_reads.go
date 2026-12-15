package server

import (
	"context"

	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/runtime"
)

// pollPaneProcess observes one pane's foreground process. Tests replace it to
// model a slow scan.
var pollPaneProcess = (*runtime.Pane).PollProcess

// pollRequestProcesses gives explicit pane and agent reads a fresh process
// observation without running it on the app loop. A foreground scan probes
// the process table and the guard sync it triggers checks files; on a loaded
// machine either can take seconds, and a pane list scans every pane. The
// loop only names the panes the request reports; the scans run on the
// caller's goroutine, and the loop then builds the reply from the published
// snapshots.
func (s *Server) pollRequestProcesses(ctx context.Context, req *api.Request) {
	switch req.Method {
	case api.MethodPaneList, api.MethodPaneGet, api.MethodPaneCurrent,
		api.MethodAgentList, api.MethodAgentGet, api.MethodAgentExplain:
	default:
		return
	}
	var panes []*runtime.Pane
	if !s.app.DoContext(ctx, func() { panes = s.processReadTargets(req) }) {
		return
	}
	for _, p := range panes {
		if ctx.Err() != nil {
			return
		}
		pollPaneProcess(p)
	}
}

// processReadTargets runs on the app loop. It mirrors the panes each read
// reports; a request that will fail names no pane.
func (s *Server) processReadTargets(req *api.Request) []*runtime.Pane {
	var pids []int
	switch req.Method {
	case api.MethodPaneList:
		var p api.PaneListParams
		if req.DecodeParams(&p) != nil {
			return nil
		}
		st := s.app.State()
		for i, ws := range st.Workspaces {
			if p.WorkspaceID != nil && *p.WorkspaceID != "" && s.findWorkspace(*p.WorkspaceID) != i {
				continue
			}
			for _, t := range ws.Tabs {
				pids = append(pids, t.Layout.PaneIDs()...)
			}
		}
		if st.Overlay != nil {
			pids = append(pids, st.Overlay.PaneID)
		}
	case api.MethodPaneGet:
		var p api.PaneTarget
		if req.DecodeParams(&p) != nil {
			return nil
		}
		if pid, _, _, ok := s.findPane(p.PaneID); ok {
			pids = append(pids, pid)
		}
	case api.MethodPaneCurrent:
		var p api.PaneCurrentParams
		if req.DecodeParams(&p) != nil {
			return nil
		}
		if pid, err := s.resolveCallerPane(p.CallerPaneID, p.CallerProcessID); err == nil {
			pids = append(pids, pid)
		}
	case api.MethodAgentList:
		s.eachPane(func(pid, _, _ int) {
			if s.isAgentPane(pid) {
				pids = append(pids, pid)
			}
		})
	case api.MethodAgentGet, api.MethodAgentExplain:
		var p api.AgentTarget
		if req.DecodeParams(&p) != nil {
			return nil
		}
		// A pane whose agent is not yet observed is still observed here, so
		// the agent check in the handler sees the fresh result.
		if t, err := s.resolveTarget(p.Target, false); err == nil {
			pids = append(pids, t.pid)
		}
	}
	panes := make([]*runtime.Pane, 0, len(pids))
	seen := map[int]bool{}
	for _, pid := range pids {
		if seen[pid] {
			continue
		}
		seen[pid] = true
		if p := s.app.Supervisor().Get(pid); p != nil {
			panes = append(panes, p)
		}
	}
	return panes
}
