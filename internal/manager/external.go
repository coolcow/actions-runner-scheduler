package manager

import (
	"math"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/plan"
)

// externalLoad keeps the measurements of the load outside the runners within a window; the
// budget leaves room for the peak of the window.
type externalLoad struct {
	samples []externalSample
	peak    plan.Budget
}

type externalSample struct {
	at         time.Time
	cpuPercent float64
	memoryMB   int
}

// ObserveExternal takes one measurement of what containers outside the runners use (CPU in
// percent of one core, memory in MB) and lowers or raises the budget to leave room for the peak
// of the last window. Runners that already run are never stopped: a lower budget only holds
// back new ones.
func (m *Manager) ObserveExternal(cpuPercent float64, memoryMB int, window time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.external == nil {
		m.external = &externalLoad{}
	}
	e, now := m.external, m.now()
	e.samples = append(e.samples, externalSample{now, cpuPercent, memoryMB})
	for len(e.samples) > 1 && now.Sub(e.samples[0].at) > window {
		e.samples = e.samples[1:]
	}
	var cpu float64
	var mem int
	for _, s := range e.samples {
		cpu, mem = max(cpu, s.cpuPercent), max(mem, s.memoryMB)
	}
	// Whole cores, rounded: a few idle containers at 3 % do not cost a core, two at 60 % do.
	e.peak = plan.Budget{CPU: int(math.Round(cpu / 100)), MemoryMB: mem}
	before := m.budget
	m.budget = m.host.BudgetBeside(m.cap, e.peak)
	if m.budget != before {
		m.log.Info("budget follows external load", "externalCpu", e.peak.CPU, "externalMemoryMB", e.peak.MemoryMB,
			"budgetCpu", m.budget.CPU, "budgetMemoryMB", m.budget.MemoryMB)
		if m.budget.CPU > before.CPU || m.budget.MemoryMB > before.MemoryMB {
			m.wake()
		}
	}
}
