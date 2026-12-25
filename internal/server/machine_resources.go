package server

import (
	"context"
	"sync"
	"time"

	"github.com/kazuph/ikesu/internal/endpoint"
	"github.com/kazuph/ikesu/internal/machinestat"
	"github.com/kazuph/ikesu/internal/sidebarplugin"
)

// resourceState hands this machine's measurements to the displays that draw
// them. Nothing is measured while no display wants them.
type resourceState struct {
	// send orders the messages: a display never gets a measurement after
	// the one that turned them off. It is held while posting, mu is not,
	// because a failed post unsubscribes its display.
	send sync.Mutex

	mu      sync.Mutex
	off     bool
	clients map[*clientConn]bool
	last    *machinestat.Report // nil until measured for the current displays
	lastAt  time.Time           // wall clock: it goes on while the machine sleeps
	wake    chan struct{}
}

func (r *resourceState) signal() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *resourceState) subscribe(c *clientConn) {
	r.send.Lock()
	defer r.send.Unlock()
	r.mu.Lock()
	if r.clients == nil {
		r.clients = map[*clientConn]bool{}
	}
	r.clients[c] = true
	last := r.last
	if age := time.Now().Round(0).Sub(r.lastAt); age < 0 || age > 2*endpoint.MachineResourcesInterval {
		last = nil // the display would take it for a new one
	}
	if r.off {
		last = &machinestat.Report{Off: true}
	}
	r.signal()
	r.mu.Unlock()
	if last != nil {
		c.post(clientMsg{Type: endpoint.MachineResources, MachineResources: last})
	}
}

func (r *resourceState) unsubscribe(c *clientConn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.clients[c] {
		delete(r.clients, c)
		r.signal()
	}
}

// configure applies [ui] machine_resources.
func (r *resourceState) configure(enabled bool) {
	r.send.Lock()
	defer r.send.Unlock()
	r.mu.Lock()
	changed := r.off == enabled
	r.off = !enabled
	r.last = nil
	clients := r.list()
	r.signal()
	r.mu.Unlock()
	if changed && !enabled {
		post(clients, &machinestat.Report{Off: true})
	}
}

func (r *resourceState) publish(report machinestat.Report) {
	r.send.Lock()
	defer r.send.Unlock()
	r.mu.Lock()
	var clients []*clientConn
	if !r.off {
		r.last, r.lastAt = &report, time.Now().Round(0)
		clients = r.list()
	}
	r.mu.Unlock()
	post(clients, &report)
}

func (r *resourceState) list() []*clientConn {
	clients := make([]*clientConn, 0, len(r.clients))
	for c := range r.clients {
		clients = append(clients, c)
	}
	return clients
}

func post(clients []*clientConn, report *machinestat.Report) {
	for _, c := range clients {
		c.post(clientMsg{Type: endpoint.MachineResources, MachineResources: report})
	}
}

// state reports whether a display wants measurements, and whether it already
// has one. Without a display the last one is forgotten: it would be old by
// the time the next display connects.
func (r *resourceState) state() (wanted, measured bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	wanted = !r.off && len(r.clients) > 0
	if !wanted {
		r.last = nil
	}
	return wanted, r.last != nil
}

// scriptScanTimeout bounds the search for the machine's own scripts.
const scriptScanTimeout = 2 * time.Second

// resourceProbes live as long as the server, so that a disk, a GPU or a
// folder that does not answer is asked once, not once per display.
type resourceProbes struct {
	sampler machinestat.Sampler
	scan    machinestat.Probe[[]sidebarplugin.Item]
	items   machinestat.Probe[[]sidebarplugin.Item]
}

// resourceLoop measures this machine until the server ends.
func (s *Server) resourceLoop() {
	var probes resourceProbes
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-s.app.Done()
		cancel()
	}()
	for ctx.Err() == nil {
		if wanted, _ := s.resources.state(); wanted {
			s.measureResources(ctx, &probes)
			continue
		}
		select {
		case <-ctx.Done():
		case <-s.resources.wake:
		}
	}
}

// measureResources measures while a display wants it.
func (s *Server) measureResources(ctx context.Context, probes *resourceProbes) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	changed := make(chan struct{}, 1)
	scripts := &sidebarplugin.Runner{Dir: sidebarplugin.MachineDir(s.configPath), OnChange: func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	}}
	items, running := probes.scan.Get(ctx, scriptScanTimeout, scripts.Scan)
	if running {
		go scripts.Run(ctx)
	}
	for {
		started := time.Now()
		if len(items) == 0 {
			s.resources.publish(probes.sampler.Sample(ctx))
		} else if report, ready := scriptReport(items); ready {
			s.resources.publish(report)
		}
		next := time.NewTimer(max(time.Second, endpoint.MachineResourcesInterval-time.Since(started)))
		for waiting := true; waiting; {
			select {
			case <-ctx.Done():
				next.Stop()
				return
			case <-next.C:
				waiting = false
			case <-changed:
				waiting = false
			case <-s.resources.wake:
				wanted, measured := s.resources.state()
				if !wanted {
					next.Stop()
					return
				}
				waiting = measured
			}
		}
		next.Stop()
		if running {
			// A rescan holds the runner while it reads the folder.
			items, _ = probes.items.Get(ctx, scriptScanTimeout, scripts.Items)
		}
	}
}

// scriptReport joins the output of the machine's own scripts. A script that
// failed shows why instead of its previous output, and scripts that print
// nothing hide the row. It is not ready until every script has run once.
func scriptReport(items []sidebarplugin.Item) (machinestat.Report, bool) {
	var lines []string
	for _, it := range items {
		switch {
		case !it.Ran:
			return machinestat.Report{}, false
		case it.Err != "":
			lines = append(lines, it.Name+": "+it.Err)
		default:
			lines = append(lines, it.Lines...)
		}
	}
	lines = lines[:min(len(lines), machinestat.MaxScriptLines)]
	return machinestat.Report{Off: len(lines) == 0, Script: lines}, true
}
