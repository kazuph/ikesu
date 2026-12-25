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
	var last *machinestat.Report
	if age := time.Now().Round(0).Sub(r.lastAt); r.last != nil && age >= 0 && age <= 2*endpoint.MachineResourcesInterval {
		aged := *r.last
		aged.Age = age
		last = &aged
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
	scripts *sidebarplugin.Runner
	changed chan struct{} // a script printed something else
	scan    machinestat.Probe[[]sidebarplugin.Item]
	scanned bool // the folder answered at least once
	present bool // and held scripts
}

func newResourceProbes(configPath string) *resourceProbes {
	p := &resourceProbes{changed: make(chan struct{}, 1)}
	p.scripts = &sidebarplugin.Runner{Dir: sidebarplugin.MachineDir(configPath), OnChange: func() {
		select {
		case p.changed <- struct{}{}:
		default:
		}
	}}
	return p
}

// measure returns what the displays should show now, or false while the
// machine's own scripts have not answered yet. first is set when no display
// was there before, so that the output of a script that is due again is old.
func (p *resourceProbes) measure(ctx context.Context, first bool) (machinestat.Report, bool) {
	items, ok := p.scan.Get(ctx, scriptScanTimeout, p.scripts.Scan)
	if ok {
		p.scanned, p.present = true, len(items) > 0
	}
	switch {
	case ok && p.present:
		// Scripts outlive the display that asked, up to their own limit.
		started := p.scripts.RunDue(context.WithoutCancel(ctx), time.Second)
		if first && started > 0 {
			return machinestat.Report{}, false
		}
		return scriptReport(items)
	case !p.scanned || p.present:
		// The folder does not answer. Its scripts, if any, come first, so
		// the machine's numbers must not take their place.
		return machinestat.Report{}, true
	}
	return p.sampler.Sample(ctx), true
}

// resourceLoop measures this machine until the server ends.
func (s *Server) resourceLoop() {
	probes := newResourceProbes(s.configPath)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-s.app.Done()
		cancel()
	}()
	for ctx.Err() == nil {
		if wanted, _ := s.resources.state(); wanted {
			s.measureResources(ctx, probes)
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
	for first := true; ; first = false {
		started := time.Now()
		if report, ready := probes.measure(ctx, first); ready {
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
			case <-probes.changed:
				waiting = false
			case <-s.resources.wake:
				wanted, measured := s.resources.state()
				if !wanted {
					next.Stop()
					return
				}
				// Scripts that have not answered yet are waited for.
				waiting = measured || probes.present
			}
		}
		next.Stop()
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
