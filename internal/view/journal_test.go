package view

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/coolcow/actions-runner-scheduler/internal/dispatch"
)

func TestOverviewKeepsTheJournalAcrossRestartsOfTheCoordinator(t *testing.T) {
	epoch, entries := "a", []dispatch.Entry{{Seq: 1, Kind: dispatch.EntrySeen}, {Seq: 2, Kind: dispatch.EntryAssigned, Node: "n1"}}
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(OverviewKeyHeader) != OverviewKey("secret") {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		asked = append(asked, r.URL.Query().Get("after"))
		var out []dispatch.Entry
		for _, e := range entries {
			if after := r.URL.Query().Get("after"); after == "0" || (after == "2" && e.Seq > 2) {
				out = append(out, e)
			}
		}
		_ = json.NewEncoder(w).Encode(dispatch.Journal{Epoch: epoch, Entries: out})
	}))
	defer srv.Close()
	r := NewRegistry(&Config{}, "secret")
	read := func() { r.readJournal(context.Background(), srv.Client(), srv.URL) }
	read()
	if j := r.Journal(0); len(j.Entries) != 2 || j.Entries[1].Node != "n1" || j.Entries[1].Seq != 2 {
		t.Fatalf("first read: %+v", j)
	}
	// The coordinator restarts: its numbers start anew, the overview's go on.
	epoch, entries = "b", []dispatch.Entry{{Seq: 1, Kind: dispatch.EntrySeen, Node: "n2"}}
	read()
	read()
	j := r.Journal(2)
	if len(j.Entries) != 1 || j.Entries[0].Seq != 3 || j.Entries[0].Node != "n2" {
		t.Fatalf("after the restart: %+v (asked %v)", j, asked)
	}
	if len(r.Journal(0).Entries) != 3 {
		t.Fatalf("the old entries are gone: %+v", r.Journal(0))
	}
}
