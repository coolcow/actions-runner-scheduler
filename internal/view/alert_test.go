package view

import (
	"context"
	"fmt"
	"github.com/coolcow/arsch/internal/manager"
	"github.com/coolcow/arsch/internal/plan"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coolcow/arsch/internal/config"
)

type received struct {
	mu    sync.Mutex
	posts []http.Header
}

func (r *received) titles() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var t []string
	for _, h := range r.posts {
		t = append(t, h.Get("Title"))
	}
	return t
}

func TestAlertOnSilentHostAndWhenItIsBack(t *testing.T) {
	var got received
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		got.mu.Lock()
		got.posts = append(got.posts, req.Header.Clone())
		got.mu.Unlock()
	}))
	defer srv.Close()

	r, c := newRegistry(t)
	report(t, r, "secret", state("dev", config.LifetimePermanent, 0))
	report(t, r, "secret", state("desktop", config.LifetimeTemporary, 0))
	a := &Alerter{URL: srv.URL, Token: "hook", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx := context.Background()

	a.Check(ctx, r.Overview())
	if len(got.titles()) != 0 {
		t.Fatalf("alert while all fresh: %v", got.titles())
	}
	c.t = c.t.Add(2 * time.Minute)
	a.Check(ctx, r.Overview())
	a.Check(ctx, r.Overview())
	if tt := got.titles(); len(tt) != 1 || tt[0] != "dev stopped reporting" {
		t.Fatalf("silent: %v (want one alert for the permanent host, none for the idle temporary one)", tt)
	}
	if h := got.posts[0]; h.Get("Authorization") != "Bearer hook" || h.Get("Priority") != "high" {
		t.Fatalf("headers %v", h)
	}
	report(t, r, "secret", state("dev", config.LifetimePermanent, 0))
	a.Check(ctx, r.Overview())
	if tt := got.titles(); len(tt) != 2 || tt[1] != "dev is back" {
		t.Fatalf("back: %v", tt)
	}
}

func TestNoAlertForHostAlreadySilentAtStart(t *testing.T) {
	var got received
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		got.mu.Lock()
		got.posts = append(got.posts, req.Header.Clone())
		got.mu.Unlock()
	}))
	defer srv.Close()
	r, c := newRegistry(t)
	report(t, r, "secret", state("dev", config.LifetimePermanent, 0))
	c.t = c.t.Add(2 * time.Minute)
	a := &Alerter{URL: srv.URL, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	a.Check(context.Background(), r.Overview())
	if len(got.titles()) != 0 {
		t.Fatalf("alert for a host first seen silent: %v", got.titles())
	}
}

func TestAlertURLMustBeHTTP(t *testing.T) {
	if _, err := Parse([]byte(`{"alert":{"url":"ftp://x"}}`)); err == nil {
		t.Fatal("ftp alert url accepted")
	}
	if c, err := Parse([]byte(`{"alert":{"url":"https://ntfy.sh/topic"}}`)); err != nil || c.Alert.URL == "" {
		t.Fatalf("%v %+v", err, c)
	}
}

// hook records the alerts posted to it.
func hook(t *testing.T) (*received, *Alerter) {
	t.Helper()
	got := &received{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		got.mu.Lock()
		h := req.Header.Clone()
		h.Set("X-Body", string(b))
		got.posts = append(got.posts, h)
		got.mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	return got, &Alerter{URL: srv.URL, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

var t0 = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

func overviewAt(now time.Time, classes ...manager.ClassStatus) Overview {
	return Overview{Time: now, Hosts: []Host{{Name: "build-1", Status: HostOK, LastSeen: now,
		State: &manager.State{Status: manager.Status{Host: "build-1", Classes: classes}}}}}
}

func at(t time.Time) *time.Time { return &t }

func TestAlertWhenJobsWaitLongOnceAndWhenTheyMove(t *testing.T) {
	got, a := hook(t)
	ctx := context.Background()
	waiting := manager.ClassStatus{Name: "check", Waiting: 2, WaitingSince: at(t0),
		Hold: &plan.Hold{Reason: plan.ReasonReserved, Blocker: "release"}}
	a.Check(ctx, overviewAt(t0.Add(29*time.Minute), waiting))
	if len(got.titles()) != 0 {
		t.Fatalf("alert before 30 minutes: %v", got.titles())
	}
	a.Check(ctx, overviewAt(t0.Add(31*time.Minute), waiting))
	a.Check(ctx, overviewAt(t0.Add(45*time.Minute), waiting))
	if tt := got.titles(); len(tt) != 1 || tt[0] != "Jobs of check on build-1 wait long" {
		t.Fatalf("waiting: %v, want one alert", tt)
	}
	if b := got.posts[0].Get("X-Body"); !strings.Contains(b, "31 minutes") || !strings.Contains(b, "room is kept for release") {
		t.Fatalf("body %q", b)
	}
	a.Check(ctx, overviewAt(t0.Add(46*time.Minute), manager.ClassStatus{Name: "check"}))
	a.Check(ctx, overviewAt(t0.Add(47*time.Minute), manager.ClassStatus{Name: "check"}))
	if tt := got.titles(); len(tt) != 2 || tt[1] != "Jobs of check on build-1 move again" {
		t.Fatalf("moved: %v", tt)
	}
}

func TestAlertWaitThresholdIsConfigurable(t *testing.T) {
	got, a := hook(t)
	a.Rules.WaitMinutes = 5
	a.Check(context.Background(), overviewAt(t0.Add(6*time.Minute), manager.ClassStatus{Name: "check", WaitingSince: at(t0)}))
	if len(got.titles()) != 1 {
		t.Fatalf("%v, want an alert after 5 minutes", got.titles())
	}
}

func TestAlertWhenClassDoesNotReachGitHub(t *testing.T) {
	got, a := hook(t)
	ctx := context.Background()
	off := manager.ClassStatus{Name: "check", Offline: &manager.Offline{Since: t0, Reason: "GitHub rejected the token"}}
	a.Check(ctx, overviewAt(t0.Add(5*time.Minute), off))
	a.Check(ctx, overviewAt(t0.Add(11*time.Minute), off))
	a.Check(ctx, overviewAt(t0.Add(12*time.Minute), manager.ClassStatus{Name: "check"}))
	tt := got.titles()
	if len(tt) != 2 || tt[0] != "check on build-1 does not reach GitHub" || tt[1] != "check on build-1 reaches GitHub again" {
		t.Fatalf("%v", tt)
	}
	if b := got.posts[0].Get("X-Body"); !strings.Contains(b, "rejected the token") || got.posts[0].Get("Priority") != "high" {
		t.Fatalf("%q %v", b, got.posts[0])
	}
}

func TestAlertWhenRunnersFailToStartEndsOnlyWhenOneStarts(t *testing.T) {
	got, a := hook(t)
	ctx := context.Background()
	for i, f := range []int{1, 2, 3, 4, 2, 0, 0} {
		a.Check(ctx, overviewAt(t0.Add(time.Duration(i)*time.Minute), manager.ClassStatus{Name: "check", Failures: f}))
	}
	tt := got.titles()
	if len(tt) != 2 || tt[0] != "Runners of check on build-1 fail to start" || tt[1] != "Runners of check on build-1 start again" {
		t.Fatalf("%v", tt)
	}
}

func oomAt(when time.Time, job string) manager.Event {
	return manager.Event{Time: when, Kind: manager.EventOOM, Class: "check", Runner: "r1", Count: 1,
		Job: &manager.Job{Repo: "example-org/app", Name: job}}
}

func TestAlertOnOutOfMemoryAtMostEveryQuarterHour(t *testing.T) {
	got, a := hook(t)
	ctx := context.Background()
	ov := func(now time.Time, events ...manager.Event) Overview {
		o := overviewAt(now, manager.ClassStatus{Name: "check"})
		o.Hosts[0].State.Events = events
		return o
	}
	old := oomAt(t0.Add(-time.Hour), "old")
	a.Check(ctx, ov(t0, old))
	if len(got.titles()) != 0 {
		t.Fatalf("alert for a kill from before the overview saw the node: %v", got.titles())
	}
	e1 := oomAt(t0.Add(time.Minute), "e2e")
	a.Check(ctx, ov(t0.Add(time.Minute), old, e1))
	a.Check(ctx, ov(t0.Add(2*time.Minute), old, e1))
	if tt := got.titles(); len(tt) != 1 || tt[0] != "A job of check on build-1 ran out of memory" || !strings.Contains(got.posts[0].Get("X-Body"), `"e2e"`) {
		t.Fatalf("first kill: %v", tt)
	}
	e2, e3 := oomAt(t0.Add(3*time.Minute), "lint"), oomAt(t0.Add(4*time.Minute), "unit")
	a.Check(ctx, ov(t0.Add(4*time.Minute), old, e1, e2, e3))
	a.Check(ctx, ov(t0.Add(10*time.Minute), old, e1, e2, e3))
	if len(got.titles()) != 1 {
		t.Fatalf("within 15 minutes: %v", got.titles())
	}
	a.Check(ctx, ov(t0.Add(16*time.Minute), old, e1, e2, e3))
	tt := got.titles()
	if len(tt) != 2 || tt[1] != "More jobs of check on build-1 ran out of memory" {
		t.Fatalf("after 15 minutes: %v", tt)
	}
	if b := got.posts[1].Get("X-Body"); !strings.Contains(b, "killed 2 processes") || !strings.Contains(b, `"unit"`) {
		t.Fatalf("summary %q", b)
	}
}

func TestAlertsAreLimitedPerMinute(t *testing.T) {
	got, a := hook(t)
	var classes []manager.ClassStatus
	for i := range 15 {
		classes = append(classes, manager.ClassStatus{Name: fmt.Sprintf("c%02d", i), WaitingSince: at(t0)})
	}
	a.Check(context.Background(), overviewAt(t0.Add(time.Hour), classes...))
	tt := got.titles()
	if len(tt) != 10 || tt[9] != "6 more alerts" || !strings.Contains(got.posts[9].Get("X-Body"), "c14") {
		t.Fatalf("%d alerts, last %q", len(tt), tt[len(tt)-1])
	}
	classes[0].WaitingSince = nil
	a.Check(context.Background(), overviewAt(t0.Add(time.Hour+30*time.Second), classes...))
	if len(got.titles()) != 10 {
		t.Fatal("alert beyond the limit within the minute")
	}
	a.Check(context.Background(), overviewAt(t0.Add(time.Hour+61*time.Second), classes...))
	if tt := got.titles(); len(tt) != 11 || tt[10] != "Jobs of c00 on build-1 move again" {
		t.Fatalf("held back alert: %v", tt)
	}
}

func TestMutedAlertKinds(t *testing.T) {
	got, a := hook(t)
	a.Rules.Mute = []string{AlertWait, AlertStart}
	a.Check(context.Background(), overviewAt(t0.Add(time.Hour), manager.ClassStatus{Name: "check", WaitingSince: at(t0), Failures: 9}))
	if len(got.titles()) != 0 {
		t.Fatalf("muted alerts sent: %v", got.titles())
	}
}

func TestAlertConfigIsChecked(t *testing.T) {
	for _, bad := range []string{
		`{"alert":{"url":"https://ntfy.sh/t","waitMinutes":-1}}`,
		`{"alert":{"url":"https://ntfy.sh/t","mute":["disk"]}}`,
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	c, err := Parse([]byte(`{"alert":{"url":"https://ntfy.sh/t","waitMinutes":20,"mute":["oom"]}}`))
	if err != nil || c.Alert.WaitMinutes != 20 || !c.Alert.muted(AlertOOM) {
		t.Fatalf("%v %+v", err, c.Alert)
	}
}
