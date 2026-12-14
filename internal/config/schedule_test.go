package config

import (
	"strings"
	"testing"
	"time"
)

func schedule(t *testing.T, js string) *Schedule {
	t.Helper()
	h, err := Parse([]byte(strings.Replace(valid, `"reserveCpus":2`, `"reserveCpus":2,"schedule":`+js, 1)))
	if err != nil {
		t.Fatal(err)
	}
	return h.Schedule
}

func TestScheduleWindowsRunPastMidnightAndByDay(t *testing.T) {
	s := schedule(t, `{"timeZone":"Europe/Berlin","windows":[
	  {"days":["mon","tue","wed","thu","fri"],"from":"18:00","to":"07:00"},
	  {"days":["sat","sun"],"from":"00:00","to":"00:00"}]}`)
	berlin, _ := time.LoadLocation("Europe/Berlin")
	at := func(day, hh, mm int) time.Time { return time.Date(2026, 11, day, hh, mm, 0, 0, berlin) } // 9 Nov 2026 = Monday
	for _, c := range []struct {
		t    time.Time
		open bool
	}{
		{at(9, 12, 0), false}, // Monday noon
		{at(9, 18, 0), true},  // Monday evening
		{at(10, 6, 59), true}, // Tuesday early, from Monday's window
		{at(10, 7, 0), false}, // Tuesday 07:00
		{at(14, 12, 0), true}, // Saturday, all day
		{at(16, 6, 0), false}, // Monday early: Sunday's whole-day window ended at midnight
		{at(13, 23, 0), true}, // Friday night
		{at(14, 3, 0), true},  // Saturday early
	} {
		if got := s.Open(c.t); got != c.open {
			t.Errorf("%s: open %v", c.t.Format("Mon 15:04"), got)
		}
	}
	if next := s.Next(at(9, 12, 0)); !next.Equal(at(9, 18, 0)) {
		t.Errorf("next after Monday noon: %s", next)
	}
	if next := s.Next(at(9, 20, 0)); !next.Equal(at(10, 7, 0)) {
		t.Errorf("next after Monday evening: %s", next)
	}
	var none *Schedule
	if !none.Open(at(9, 12, 0)) {
		t.Error("no schedule must mean always open")
	}
}

func TestScheduleRejectsNonsense(t *testing.T) {
	for _, js := range []string{`{"windows":[]}`, `{"timeZone":"Mars/Olympus","windows":[{"from":"18:00","to":"07:00"}]}`,
		`{"windows":[{"from":"25:00","to":"07:00"}]}`, `{"windows":[{"days":["someday"],"from":"18:00","to":"07:00"}]}`,
		`{"windows":[{"from":"6:00","to":"07:00"}]}`} {
		if _, err := Parse([]byte(strings.Replace(valid, `"reserveCpus":2`, `"reserveCpus":2,"schedule":`+js, 1))); err == nil {
			t.Errorf("%s accepted", js)
		}
	}
}

func TestScheduleWithoutTimeZoneUsesLocalTime(t *testing.T) {
	paris, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Fatal(err)
	}
	old := time.Local
	time.Local = paris
	t.Cleanup(func() { time.Local = old })
	s := schedule(t, `{"windows":[{"from":"19:00","to":"07:00"}]}`)
	at := time.Date(2026, 12, 14, 18, 30, 0, 0, time.UTC) // 19:30 in Paris, 18:30 UTC
	if !s.Open(at) {
		t.Error("19:30 local time must be inside 19:00-07:00")
	}
	if next := s.Next(time.Date(2026, 12, 14, 12, 0, 0, 0, paris)); !next.Equal(time.Date(2026, 12, 14, 19, 0, 0, 0, paris)) {
		t.Errorf("next opening %s, want 19:00 Paris", next)
	}
}
