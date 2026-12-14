package api

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/coolcow/arsch/internal/view"
)

// MetricsContentType is the Prometheus text exposition format, version 0.0.4.
const MetricsContentType = "text/plain; version=0.0.4; charset=utf-8"

// metric is one family of the exposition: its name, type, help text and samples.
type metric struct {
	name, kind, help string
	samples          []sample
}

type sample struct {
	labels []string // name, value, name, value, ...
	value  float64
}

// metrics collects the families in the order they are first named.
type metrics struct {
	order  []string
	family map[string]*metric
}

func (m *metrics) add(name, kind, help string, value float64, labels ...string) {
	f, ok := m.family[name]
	if !ok {
		f = &metric{name: name, kind: kind, help: help}
		m.family[name] = f
		m.order = append(m.order, name)
	}
	f.samples = append(f.samples, sample{labels: labels, value: value})
}

func (m *metrics) gauge(name, help string, value float64, labels ...string) {
	m.add(name, "gauge", help, value, labels...)
}

func (m *metrics) write(w io.Writer) {
	for _, name := range m.order {
		f := m.family[name]
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", f.name, f.help, f.name, f.kind)
		for _, s := range f.samples {
			fmt.Fprintf(w, "%s%s %s\n", f.name, labelText(s.labels), formatValue(s.value))
		}
	}
}

func labelText(labels []string) string {
	if len(labels) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteByte('{')
	for i := 0; i+1 < len(labels); i += 2 {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(labels[i])
		b.WriteString(`="`)
		b.WriteString(labelEscaper.Replace(labels[i+1]))
		b.WriteByte('"')
	}
	b.WriteByte('}')
	return b.String()
}

var labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func formatValue(v float64) string {
	if v == math.Trunc(v) && math.Abs(v) < 1e15 {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

func boolValue(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

const mib = 1 << 20

// getMetrics answers GET /api/v1/metrics: what the overview knows of every host, in the text
// format Prometheus scrapes. A host that does not report now (status other than ok) only gives
// its status, so a host that fell silent shows no runners it may no longer have.
func (s *Server) getMetrics(w http.ResponseWriter, r *http.Request, _ Client) {
	now := s.Now()
	_, hosts := s.hostsOf(r)
	sort.Slice(hosts, func(i, j int) bool { return hosts[i].Name < hosts[j].Name })
	m := &metrics{family: map[string]*metric{}}

	m.gauge("runner_scheduler_info", "The overview's build: always 1.", 1,
		"version", s.meta.Version, "scheduler_version", s.meta.SchedulerVersion)
	for _, h := range hosts {
		m.gauge("runner_scheduler_host_up", "1 while the host reports to the overview, 0 when it signed off or fell silent.",
			boolValue(h.Status == view.HostOK), "host", h.Name)
		for _, st := range []string{view.HostOK, view.HostLeft, view.HostOff, view.HostLost} {
			m.gauge("runner_scheduler_host_status", "1 for the host's status on the page (ok, left, off, lost), 0 for the others.",
				boolValue(h.Status == st), "host", h.Name, "status", st)
		}
		if !h.LastSeen.IsZero() {
			m.gauge("runner_scheduler_host_last_report_timestamp_seconds", "When the host last reported, in seconds since 1970.",
				float64(h.LastSeen.Unix()), "host", h.Name)
		}
		m.gauge("runner_scheduler_host_update_requested", "1 while an update was requested that the host has not taken yet.",
			boolValue(h.UpdateRequested), "host", h.Name)
	}
	for _, h := range hosts {
		st := h.State
		if st == nil || h.Status != view.HostOK {
			continue
		}
		host := []string{"host", h.Name}
		m.gauge("runner_scheduler_host_info", "The scheduler's build on the host: always 1.", 1,
			"host", h.Name, "version", st.Version, "scheduler_version", st.SchedulerVersion, "lifetime", st.Lifetime)
		m.gauge("runner_scheduler_host_accepting", "1 while the host's schedule lets it take new jobs.", boolValue(st.Accepting), host...)
		m.gauge("runner_scheduler_host_capacity_cpus", "CPUs of the host.", float64(st.Capacity.CPUs), host...)
		m.gauge("runner_scheduler_host_capacity_memory_bytes", "Memory of the host.", float64(st.Capacity.MemoryMB)*mib, host...)
		m.gauge("runner_scheduler_host_budget_cpus", "CPUs the runners of the host may reserve together.", float64(st.Budget.CPU), host...)
		m.gauge("runner_scheduler_host_budget_memory_bytes", "Memory the runners of the host may reserve together.", float64(st.Budget.MemoryMB)*mib, host...)
		m.gauge("runner_scheduler_host_reserved_cpus", "CPUs the runners of the host reserve now.", float64(st.Used.CPU), host...)
		m.gauge("runner_scheduler_host_reserved_memory_bytes", "Memory the runners of the host reserve now.", float64(st.Used.MemoryMB)*mib, host...)
		if st.External != nil {
			m.gauge("runner_scheduler_host_external_cpus", "CPUs used on the host outside the runners, as the budget counts them.", float64(st.External.CPU), host...)
			m.gauge("runner_scheduler_host_external_memory_bytes", "Memory used on the host outside the runners, as the budget counts it.", float64(st.External.MemoryMB)*mib, host...)
		}
		if st.Speed != nil {
			m.gauge("runner_scheduler_host_speed", "Measured speed of one core of the host, in MB per second of a fixed compression.", st.Speed.Score, host...)
		}
		m.gauge("runner_scheduler_host_overrides", "Priority overrides in force on the host.", float64(len(st.Overrides)), host...)
		if c := st.ActionsCache; c != nil {
			m.gauge("runner_scheduler_actions_cache_up", "1 while the host's Actions cache works; 0 when its runners fall back to GitHub's.", boolValue(c.Error == ""), host...)
			m.gauge("runner_scheduler_actions_cache_max_bytes", "The most the host's Actions cache keeps on disk.", float64(c.MaxBytes), host...)
			m.gauge("runner_scheduler_actions_cache_used_bytes", "What the host's Actions cache holds now, uploads included.", float64(c.UsedBytes), host...)
			if c.FreeBytes != nil {
				m.gauge("runner_scheduler_actions_cache_disk_free_bytes", "Free space on the disk of the host's Actions cache.", float64(*c.FreeBytes), host...)
			}
			m.gauge("runner_scheduler_actions_cache_entries", "Archives in the host's Actions cache.", float64(c.Entries), host...)
			m.gauge("runner_scheduler_actions_cache_hits", "Restores from the host's Actions cache that found an archive, since the scheduler started.", float64(c.Hits), host...)
			m.gauge("runner_scheduler_actions_cache_misses", "Restores from the host's Actions cache that found none, since the scheduler started.", float64(c.Misses), host...)
			m.gauge("runner_scheduler_actions_cache_saves", "Archives saved in the host's Actions cache, since the scheduler started.", float64(c.Saves), host...)
			m.gauge("runner_scheduler_actions_cache_evictions", "Archives the host's Actions cache removed for room or age, since the scheduler started.", float64(c.Evictions), host...)
			m.gauge("runner_scheduler_actions_cache_refused", "Saves the host's Actions cache refused for want of room, since the scheduler started.", float64(c.Refused), host...)
		}
		if c := st.ImageCache; c != nil {
			m.gauge("runner_scheduler_image_cache_up", "1 while the host's image cache works; 0 when the jobs' Docker daemons pull from Docker Hub.", boolValue(c.Error == ""), host...)
			m.gauge("runner_scheduler_image_cache_max_bytes", "The most the host's image cache keeps on disk.", float64(c.MaxBytes), host...)
			m.gauge("runner_scheduler_image_cache_used_bytes", "What the host's image cache holds now, downloads included.", float64(c.UsedBytes), host...)
			if c.FreeBytes != nil {
				m.gauge("runner_scheduler_image_cache_disk_free_bytes", "Free space on the disk of the host's image cache.", float64(*c.FreeBytes), host...)
			}
			m.gauge("runner_scheduler_image_cache_items", "Layers and manifests in the host's image cache.", float64(c.Items), host...)
			m.gauge("runner_scheduler_image_cache_hits", "Pulls the host's image cache served, since the scheduler started.", float64(c.Hits), host...)
			m.gauge("runner_scheduler_image_cache_misses", "Pulls the host's image cache fetched from Docker Hub, since the scheduler started.", float64(c.Misses), host...)
			m.gauge("runner_scheduler_image_cache_served_bytes", "Bytes jobs got from the host's image cache instead of Docker Hub, since the scheduler started.", float64(c.ServedBytes), host...)
			m.gauge("runner_scheduler_image_cache_evictions", "Layers the host's image cache removed for room or age, since the scheduler started.", float64(c.Evictions), host...)
			m.gauge("runner_scheduler_image_cache_refused", "Layers the host's image cache passed on without keeping for want of room, since the scheduler started.", float64(c.Refused), host...)
		}
		if d := st.Disk; d != nil && d.Error == "" {
			m.gauge("runner_scheduler_disk_free_bytes", "Free space on the disk of the host's Docker data, as its disk guard measures it.", float64(d.FreeBytes), host...)
			m.gauge("runner_scheduler_disk_total_bytes", "Size of the disk of the host's Docker data.", float64(d.TotalBytes), host...)
			m.gauge("runner_scheduler_disk_min_free_bytes", "The disk guard cleans up when less is free.", float64(d.MinFreeBytes), host...)
			m.gauge("runner_scheduler_disk_target_free_bytes", "A cleanup of the disk guard stops when this is free.", float64(d.TargetFreeBytes), host...)
			m.gauge("runner_scheduler_disk_cleanups", "Cleanups of the host's disk guard, since the scheduler started.", float64(d.Cleanups), host...)
			m.gauge("runner_scheduler_disk_freed_bytes", "What the host's disk guard freed, since the scheduler started.", float64(d.FreedBytes), host...)
		}

		for _, c := range st.Classes {
			class := []string{"host", h.Name, "class", c.Name, "repo", c.Repo}
			m.gauge("runner_scheduler_class_priority", "Priority in force, overrides included (1 is the highest).", float64(c.Priority), class...)
			m.gauge("runner_scheduler_class_weight", "CPUs one runner of the class reserves.", float64(c.Weight), class...)
			m.gauge("runner_scheduler_class_paused", "1 while an override pauses the class on the host.", boolValue(c.Paused), class...)
			m.gauge("runner_scheduler_class_exclusive", "1 while the class runs exclusively.", boolValue(c.Exclusive), class...)
			m.gauge("runner_scheduler_class_runners", "Runners of the class on the host.", float64(c.Runners), class...)
			m.gauge("runner_scheduler_class_busy_runners", "Runners of the class that run a job.", float64(c.Busy), class...)
			m.gauge("runner_scheduler_class_waiting_jobs", "Jobs that wait for a runner of the class on the host.", float64(c.Waiting), class...)
			wait := 0.0
			if c.WaitingSince != nil && c.Waiting > 0 {
				wait = max(0, now.Sub(*c.WaitingSince).Seconds())
			}
			m.gauge("runner_scheduler_class_oldest_wait_seconds", "How long the longest waiting job of the class has waited (0 when none waits).", wait, class...)
			reason := ""
			if c.Hold != nil {
				reason = c.Hold.Reason
			}
			m.gauge("runner_scheduler_class_held", "1 while waiting jobs get no runner, with the reason (budget, max, reserved, exclusive, paused, backoff).",
				boolValue(reason != ""), append(class, "reason", reason)...)
			m.gauge("runner_scheduler_class_start_failures", "Failed runner starts in a row.", float64(c.Failures), class...)
			m.gauge("runner_scheduler_class_offline", "1 while the class's listener does not reach GitHub, so no job arrives for it.", boolValue(c.Offline != nil), class...)

			var cpu, mem float64
			var throttled int
			for _, run := range c.RunnerList {
				if u := run.Usage; u != nil {
					cpu += u.CPUPercent / 100
					mem += float64(u.MemoryMB) * mib
					if u.Throttled {
						throttled++
					}
				}
			}
			m.gauge("runner_scheduler_class_cpu_used_cores", "CPU the runners of the class use now, in cores.", cpu, class...)
			m.gauge("runner_scheduler_class_memory_used_bytes", "Memory the runners of the class use now.", mem, class...)
			m.gauge("runner_scheduler_class_memory_throttled_runners", "Runners of the class that work at their memory limit now.", float64(throttled), class...)
		}
	}
	w.Header().Set("Content-Type", MetricsContentType)
	w.WriteHeader(http.StatusOK)
	m.write(w)
}
