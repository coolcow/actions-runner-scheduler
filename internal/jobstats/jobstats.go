// Package jobstats keeps what the jobs of a node used: per job how long it waited and ran, and
// the CPU and memory its runner took while it ran. From the jobs of the last weeks it sums up
// each class and suggests the weight and memory to reserve for it (docs/job-statistics.md).
//
// The node keeps the jobs in one file of JSON lines, at most MaxRecords of them and none older
// than MaxAge, so the file stays below about a megabyte. Nothing changes a class by itself: the
// suggestion is for a person to take or leave.
package jobstats

import (
	"bufio"
	"bytes"
	"encoding/json"
	"math"
	"os"
	"slices"
	"sync"
	"time"
)

// Record is one finished job on the node.
type Record struct {
	Class string `json:"class"`
	Repo  string `json:"repo,omitempty"`
	Job   string `json:"job,omitempty"`
	RunID int64  `json:"runId,omitempty"`
	// Queued is when the job entered GitHub's queue (zero when unknown), Started when the runner
	// took it, Ended when it ended.
	Queued  time.Time `json:"queued,omitzero"`
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended"`
	Result  string    `json:"result,omitempty"`
	// Samples is how many measurements of the runner fell into the job; the fields below are
	// zero without any (a job shorter than the measuring interval).
	Samples int `json:"samples,omitempty"`
	// CPUMean and CPUMax are in cores: the mean over the job and the highest measurement.
	CPUMean float64 `json:"cpuMean,omitempty"`
	CPUMax  float64 `json:"cpuMax,omitempty"`
	// MemoryMaxMB is the highest memory measured, without the page cache the kernel can drop.
	MemoryMaxMB int `json:"memoryMaxMB,omitempty"`
	// MemoryLimitMB is the runner's memory limit while it ran (0 = none or unknown).
	MemoryLimitMB int `json:"memoryLimitMB,omitempty"`
	// OOMKills counts the processes the kernel killed for lack of memory during the job.
	OOMKills int64 `json:"oomKills,omitempty"`
}

// Meter collects the measurements of one runner while it runs a job.
type Meter struct {
	samples int
	cpuSum  float64
	cpuMax  float64
	memMax  int
	limit   int
	oom     int64
}

// Add takes one measurement: CPU in cores, memory in MB, the memory limit in MB (0 = none) and
// the container's count of OOM kills since it started (-1 when unknown).
func (m *Meter) Add(cpu float64, memoryMB, limitMB int, oomKills int64) {
	m.samples++
	m.cpuSum += cpu
	m.cpuMax = max(m.cpuMax, cpu)
	m.memMax = max(m.memMax, memoryMB)
	if limitMB > 0 {
		m.limit = limitMB
	}
	m.oom = max(m.oom, oomKills)
}

// Fill writes the measurements into r.
func (m *Meter) Fill(r *Record) {
	if m == nil || m.samples == 0 {
		return
	}
	r.Samples = m.samples
	r.CPUMean = round2(m.cpuSum / float64(m.samples))
	r.CPUMax = round2(m.cpuMax)
	r.MemoryMaxMB = m.memMax
	r.MemoryLimitMB = m.limit
	// The count is the container's since it started; an idle runner does not run out of
	// memory, so every kill is the job's.
	r.OOMKills = m.oom
}

func round2(f float64) float64 { return math.Round(f*100) / 100 }

// Limits of what a node keeps.
const (
	MaxRecords = 2000
	MaxAge     = 30 * 24 * time.Hour
	// MinJobs is how many measured jobs a class needs before it gets a suggestion.
	MinJobs = 10
)

// Store keeps the records of a node, in memory and, when it has a file, on disk. It is safe for
// concurrent use.
type Store struct {
	mu      sync.Mutex
	file    string
	records []Record
	// Now is the clock the age of records is measured with (time.Now).
	Now func() time.Time
	// summaries caches Summarize per class until the next record.
	summaries map[string]Summary
}

// Open loads the records kept in file. An empty file name keeps them in memory only; a file
// that does not exist yet starts empty, and lines that do not parse are skipped.
func Open(file string) (*Store, error) {
	s := &Store{file: file, Now: time.Now}
	if file == "" {
		return s, nil
	}
	b, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		return s, err
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var r Record
		if json.Unmarshal(sc.Bytes(), &r) == nil && r.Class != "" {
			s.records = append(s.records, r)
		}
	}
	s.trim()
	return s, s.rewrite()
}

// Add keeps a finished job. The file only grows by one line; once it holds a quarter more than
// it keeps, it is written anew without the oldest records.
func (s *Store) Add(r Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = append(s.records, r)
	s.summaries = nil
	if len(s.records) > MaxRecords*5/4 {
		s.trim()
		return s.rewrite()
	}
	if s.file == "" {
		return nil
	}
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(s.file, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// trim drops records older than MaxAge and all but the newest MaxRecords; the caller holds
// s.mu or owns s.
func (s *Store) trim() {
	cut := s.Now().Add(-MaxAge)
	s.records = slices.DeleteFunc(s.records, func(r Record) bool { return r.Ended.Before(cut) })
	if n := len(s.records) - MaxRecords; n > 0 {
		s.records = slices.Delete(s.records, 0, n)
	}
	s.summaries = nil
}

// rewrite writes all records to the file anew, through a temporary file.
func (s *Store) rewrite() error {
	if s.file == "" {
		return nil
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	for _, r := range s.records {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	tmp := s.file + ".tmp"
	if err := os.WriteFile(tmp, b.Bytes(), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.file)
}

// Records returns a copy of the kept records, oldest first.
func (s *Store) Records() []Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.records)
}

// Summary sums up the kept jobs of a class; ok is false when the node kept none.
func (s *Store) Summary(class string) (Summary, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.summaries == nil {
		s.trim()
		s.summaries = Summarize(s.records)
	}
	sum, ok := s.summaries[class]
	return sum, ok
}
