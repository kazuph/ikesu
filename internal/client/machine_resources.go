package client

import (
	"reflect"
	"time"

	"github.com/kazuph/ikesu/internal/endpoint"
	"github.com/kazuph/ikesu/internal/machinestat"
	"github.com/kazuph/ikesu/internal/render"
)

// resourcesTTL is how long a measurement stands for the machine's state now.
// It covers three missed ones, so one slow answer does not hide the numbers.
const resourcesTTL = 3*endpoint.MachineResourcesInterval + 5*time.Second

// machineResources is the last measurement an endpoint sent.
type machineResources struct {
	report  *machinestat.Report
	attempt uint64
	at      time.Time // wall clock: it goes on while this computer sleeps
}

// updateResources keeps a measurement and reports whether the sidebar changes.
func (m *machineClient) updateResources(e *managedEndpoint, report *machinestat.Report, now time.Time) bool {
	if report == nil {
		return false
	}
	before := m.resourcesShown(e, now)
	e.resources = machineResources{report: report, attempt: e.attempt, at: now.Round(0)}
	return !reflect.DeepEqual(before, m.resourcesShown(e, now))
}

// resourcesShown is what the machine's heading shows: nothing for a machine
// that is not connected or whose server is too old to measure, and unknown
// values until a measurement arrives or after they stop coming.
func (m *machineClient) resourcesShown(e *managedEndpoint, now time.Time) *render.MachineResources {
	if e == nil || e.connection == nil || e.connection.writer == nil || e.status != "online" ||
		m.settings != nil && m.settings.config != nil && !m.settings.config.MachineResourcesEnabled() ||
		!endpoint.Allows(e.connection.writer.available, 1, e.connection.writer.methods, endpoint.MachineResources) {
		return nil
	}
	r := e.resources
	if r.report == nil || r.attempt != e.attempt {
		return &render.MachineResources{Stale: true}
	}
	age := now.Round(0).Sub(r.at)
	return &render.MachineResources{Report: *r.report, Stale: age < 0 || age >= resourcesTTL}
}

// resourcesDeadline is when the shown numbers become too old.
func (m *machineClient) resourcesDeadline(e *managedEndpoint) time.Time {
	now := time.Now()
	if shown := m.resourcesShown(e, now); shown == nil || shown.Stale {
		return time.Time{}
	}
	return now.Add(e.resources.at.Add(resourcesTTL).Sub(now.Round(0)))
}
