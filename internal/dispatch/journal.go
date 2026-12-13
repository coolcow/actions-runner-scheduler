package dispatch

import (
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Kinds of Entry: what the coordinator did with a job, a class or a node.
const (
	// EntrySeen: GitHub gave the coordinator a job of a class.
	EntrySeen = "job-seen"
	// EntryAssigned: the coordinator handed a job to a node (Node), for the reason in Reason.
	EntryAssigned = "job-assigned"
	// EntryMoved: a job went from one node (From) to another (Node) that starts it at once.
	EntryMoved = "job-moved"
	// EntryWaits: no node takes the job now; Reason says why.
	EntryWaits = "job-waits"
	// EntryReturned: a node gave a job back without starting it (it went silent, left or stopped
	// offering the class); the job waits for another node.
	EntryReturned = "job-returned"
	// EntryStarted and EntryEnded: the job started on a runner of Node, or ended with Result.
	EntryStarted = "job-started"
	EntryEnded   = "job-ended"
	// EntryUnknown: GitHub assigned jobs it never offered; Count of them go out without details.
	EntryUnknown = "jobs-unknown"
	// EntryClassOn and EntryClassOff: the class's scale set got or lost its session with GitHub.
	EntryClassOn  = "class-online"
	EntryClassOff = "class-offline"
	// EntryRefused: the coordinator does not take a class from a node (Reason).
	EntryRefused = "class-refused"
	// EntrySilent: a node stopped polling; its waiting jobs go to others.
	EntrySilent = "node-silent"
)

// maxJournal bounds the journal kept in memory.
const maxJournal = 2000

// Entry is one line of the coordinator's journal: what it did and why.
type Entry struct {
	Seq      int64     `json:"seq"`
	Time     time.Time `json:"time"`
	Kind     string    `json:"kind"`
	Class    string    `json:"class,omitempty"`
	Repo     string    `json:"repo,omitempty"`
	Request  int64     `json:"request,omitempty"`
	Job      string    `json:"job,omitempty"`
	RunID    int64     `json:"runId,omitempty"`
	QueuedAt time.Time `json:"queuedAt,omitzero"`
	Node     string    `json:"node,omitempty"`
	From     string    `json:"from,omitempty"`
	Runner   string    `json:"runner,omitempty"`
	Result   string    `json:"result,omitempty"`
	Count    int       `json:"count,omitempty"`
	Reason   string    `json:"reason,omitempty"`
}

// Journal is the coordinator's journal after a sequence number, oldest first, with the epoch
// that numbers it: after a restart of the coordinator the numbers start anew.
type Journal struct {
	Epoch   string  `json:"epoch"`
	Entries []Entry `json:"entries"`
}

// Journal returns the entries after seq (0: all it keeps).
func (c *Coordinator) Journal(after int64) Journal {
	c.mu.Lock()
	defer c.mu.Unlock()
	i := sort.Search(len(c.journal), func(i int) bool { return c.journal[i].Seq > after })
	return Journal{Epoch: c.epoch, Entries: slices.Clone(c.journal[i:])}
}

// record adds an entry; the caller holds c.mu.
func (c *Coordinator) record(e Entry) {
	c.seq++
	e.Seq, e.Time = c.seq, c.now()
	c.journal = append(c.journal, e)
	if over := len(c.journal) - maxJournal; over > 0 {
		c.journal = append(c.journal[:0:0], c.journal[over:]...)
	}
}

// jobEntry is an entry about a job of a class.
func (c *Coordinator) jobEntry(kind string, cl *class, j Job) Entry {
	e := Entry{Kind: kind, Class: cl.spec.Name, Repo: cl.spec.Repo, Request: j.Request, Job: j.Name, RunID: j.RunID,
		QueuedAt: j.QueuedAt, Runner: j.Runner, Result: j.Result}
	if e.Request < 0 {
		e.Request = 0
	}
	return e
}

// whyWaiting says in words why no node takes a job of the class now. The caller holds c.mu.
func (c *Coordinator) whyWaiting(key string) string {
	cl := c.classes[key]
	if cl.offline != "" {
		return "no session with GitHub: " + cl.offline
	}
	var parts []string
	for _, m := range c.machines {
		o, ok := m.offers[key]
		switch {
		case ok && !m.fresh:
			parts = append(parts, m.name+" has not applied its last jobs yet")
		case ok && o.Room <= 0:
			parts = append(parts, m.name+" is full")
		case ok:
			parts = append(parts, fmt.Sprintf("%s takes a more urgent job first", m.name))
		default:
			if why, refused := m.refused[cl.spec.Name]; refused {
				parts = append(parts, m.name+" refused: "+why)
			}
		}
	}
	if len(parts) == 0 {
		return "no node offers the class"
	}
	sort.Strings(parts)
	return "no node has room: " + strings.Join(parts, ", ")
}

// JournalPath is where the overview reads the coordinator's journal: GET with ?after=<seq>.
const JournalPath = "/journal"

// JournalHandler serves Journal at JournalPath.
func JournalHandler(c *Coordinator) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		after, _ := strconv.ParseInt(req.URL.Query().Get("after"), 10, 64)
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, c.Journal(after))
	})
}
