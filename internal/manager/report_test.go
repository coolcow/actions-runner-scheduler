package manager

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/update"
)

func TestReporterAnnouncesAndSignsOff(t *testing.T) {
	m, _, _ := newTest(t)
	var mu sync.Mutex
	var got []State
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var st State
		if err := json.NewDecoder(r.Body).Decode(&st); err != nil {
			t.Error(err)
		}
		mu.Lock()
		got = append(got, st)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	r := &Reporter{URL: srv.URL, Token: "secret", Interval: time.Hour, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	done := make(chan struct{})
	go func() { r.Run(ctx, m); close(done) }()
	for {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if len(got) != 2 || got[0].Leaving || !got[1].Leaving {
		t.Fatalf("reports %+v", got)
	}

	bad := &Reporter{URL: srv.URL, Token: "wrong", Client: srv.Client()}
	if _, err := bad.Send(context.Background(), m.State()); err == nil {
		t.Fatal("rejected report not reported as error")
	}
}

func TestReporterPassesTheOverviewsAnswerToTheUpdater(t *testing.T) {
	m, _, _ := newTest(t)
	u := &update.Updater{Current: "aaa1111", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Check: func(context.Context, string, string) (string, error) { return "", nil },
		Apply: func(context.Context, update.Job) error { return nil }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var st State
		_ = json.NewDecoder(r.Body).Decode(&st)
		if st.Update == nil {
			t.Error("report without update status")
		}
		_ = json.NewEncoder(w).Encode(update.Order{Version: "bbb2222", Request: "r1"})
	}))
	defer srv.Close()
	r := &Reporter{URL: srv.URL, Token: "t", Interval: time.Hour, Updater: u, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	o, err := r.Send(context.Background(), r.state(m))
	if err != nil || o == nil || o.Request != "r1" {
		t.Fatal(o, err)
	}
	u.Handle(context.Background(), *o)
	u.Wait()
	if st := u.Status(); st.Request != "r1" || st.State != update.Current {
		t.Fatalf("%+v", st)
	}
}

// A new event in the decision log (a job started or ended) is reported at once, not with the
// next tick.
func TestReporterReportsChangesAtOnce(t *testing.T) {
	m, _, _ := newTest(t)
	reports := make(chan State, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var st State
		_ = json.NewDecoder(r.Body).Decode(&st)
		reports <- st
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	r := &Reporter{URL: srv.URL, Token: "t", Interval: time.Hour, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	done := make(chan struct{})
	go func() { r.Run(ctx, m); close(done) }()
	<-reports // the first report
	m.mu.Lock()
	m.record(Event{Kind: EventJobStart, Class: "x"})
	m.mu.Unlock()
	select {
	case st := <-reports:
		if len(st.Events) == 0 || st.Events[len(st.Events)-1].Kind != EventJobStart {
			t.Fatalf("report without the new event: %+v", st.Events)
		}
	case <-time.After(reportGap + 5*time.Second):
		t.Fatal("the change was not reported before the next tick")
	}
	cancel()
	<-done
}
