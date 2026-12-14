package manager

import "github.com/coolcow/arsch/internal/jobstats"

// Usage is what one runner uses right now, against its limits.
type Usage struct {
	// CPUPercent is in percent of one core (150 = one and a half cores); CPUs is the quota.
	CPUPercent float64 `json:"cpuPercent"`
	CPUs       float64 `json:"cpus"`
	MemoryMB   int     `json:"memoryMB"`
	// MemoryLimitMB is the container's memory limit (0 = none).
	MemoryLimitMB int `json:"memoryLimitMB"`
	// MemoryMaxEvents counts how often the runner hit its memory limit and was slowed down by
	// reclaim since it started; -1 when unknown.
	MemoryMaxEvents int64 `json:"memoryMaxEvents"`
	// OOMKills counts the processes the kernel killed in the runner because it ran out of
	// memory, since it started; -1 when unknown.
	OOMKills int64 `json:"oomKills,omitempty"`
	// Throttled says the counter rose since the previous measurement: the runner works at its
	// memory limit right now and runs slower than it could.
	Throttled bool `json:"throttled,omitempty"`
}

// ObserveUsage records the latest measurement of the runner containers by name. Throttled, and
// CPUs when the container's quota could not be read, are filled in here; runners without a
// measurement keep none. A rise of OOMKills goes into the decision log as EventOOM. A runner
// that runs a job adds the measurement to its job's statistics, together with its Docker
// daemon's (by DaemonName), as the class's memory covers both.
func (m *Manager) ObserveUsage(byName map[string]Usage) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.classes {
		cpus := s.cfg.Runner.CPUs
		if cpus == 0 {
			cpus = float64(s.cfg.Weight)
		}
		for name, r := range s.runners {
			u, ok := byName[name]
			if !ok {
				continue
			}
			if u.CPUs == 0 {
				// No measured quota: the one this class starts its runners with.
				u.CPUs = cpus
			}
			u.Throttled = r.usage != nil && r.usage.MemoryMaxEvents >= 0 && u.MemoryMaxEvents > r.usage.MemoryMaxEvents
			if r.usage == nil && r.adopted {
				// Found running after a restart: its kills, if any, were logged before.
				r.ooms = max(u.OOMKills, 0)
			}
			if killed := u.OOMKills - r.ooms; u.OOMKills >= 0 && killed > 0 {
				// The counter starts at 0 with the container, so a first measurement counts too.
				m.record(Event{Kind: EventOOM, Class: s.cfg.Name, Runner: name, Count: int(killed), Job: r.job})
				r.ooms = u.OOMKills
			}
			r.usage = &u
			if !r.busy || r.adopted || r.job == nil {
				continue
			}
			cpu, mem, limit, oom := u.CPUPercent/100, u.MemoryMB, u.MemoryLimitMB, u.OOMKills
			if s.cfg.Runner.Docker != nil && m.DaemonName != nil {
				if d, ok := byName[m.DaemonName(name)]; ok {
					cpu, mem, oom = cpu+d.CPUPercent/100, mem+d.MemoryMB, max(oom, 0)+max(d.OOMKills, 0)
					if limit > 0 && d.MemoryLimitMB > 0 {
						limit += d.MemoryLimitMB
					}
				}
			}
			if r.meter == nil {
				r.meter = &jobstats.Meter{}
			}
			r.meter.Add(cpu, mem, limit, oom)
		}
	}
}

// MeasureNames lists the containers to measure: every runner that was started, and the Docker daemon of each
// runner whose class has one (DaemonName).
func (m *Manager) MeasureNames() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var names []string
	for _, n := range m.order {
		s := m.classes[n]
		for name, r := range s.runners {
			if r.ready.IsZero() {
				continue // its containers do not run yet
			}
			names = append(names, name)
			if s.cfg.Runner.Docker != nil && m.DaemonName != nil {
				names = append(names, m.DaemonName(name))
			}
		}
	}
	return names
}

// RunnerNames lists the names of all runners the manager knows.
func (m *Manager) RunnerNames() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var names []string
	for _, n := range m.order {
		for name := range m.classes[n].runners {
			names = append(names, name)
		}
	}
	return names
}
