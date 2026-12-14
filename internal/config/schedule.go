package config

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Schedule limits when a host accepts new jobs, e.g. a desktop that helps only at night. Outside
// its windows the host takes no new jobs from GitHub; jobs it already took still get their
// runners, and running jobs are never stopped.
type Schedule struct {
	// TimeZone is an IANA zone such as "Europe/Berlin"; empty = the host's local time.
	TimeZone string   `json:"timeZone"`
	Windows  []Window `json:"windows"`
	loc      *time.Location
}

// Window is one recurring time span. From after To runs past midnight ("22:00" to "06:00");
// From equal to To is the whole day. Days are the days the window starts on (mon … sun), empty
// = every day.
type Window struct {
	Days []string `json:"days"`
	From string   `json:"from"`
	To   string   `json:"to"`
	days [7]bool
	from int // minutes after midnight
	to   int
}

var weekdays = map[string]time.Weekday{"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday,
	"wed": time.Wednesday, "thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday}

func clock(s string) (int, error) {
	var h, m int
	if _, err := fmt.Sscanf(s, "%d:%d", &h, &m); err != nil || h < 0 || h > 24 || m < 0 || m > 59 || (h == 24 && m != 0) || len(s) != 5 {
		return 0, fmt.Errorf("%q: HH:MM", s)
	}
	return h*60 + m, nil
}

// prepare parses the schedule; Parse calls it.
func (s *Schedule) prepare() error {
	var errs []error
	// time.LoadLocation("") is UTC, not the host's time: an empty zone means time.Local.
	loc := time.Local
	if s.TimeZone != "" {
		l, err := time.LoadLocation(s.TimeZone)
		if err != nil {
			errs = append(errs, fmt.Errorf("schedule.timeZone: %w", err))
		} else {
			loc = l
		}
	}
	s.loc = loc
	if len(s.Windows) == 0 {
		errs = append(errs, errors.New("schedule: at least one window"))
	}
	for i := range s.Windows {
		w := &s.Windows[i]
		var e1, e2 error
		w.from, e1 = clock(w.From)
		w.to, e2 = clock(w.To)
		if e1 != nil || e2 != nil {
			errs = append(errs, fmt.Errorf("schedule.windows[%d]: %w", i, errors.Join(e1, e2)))
		}
		if len(w.Days) == 0 {
			w.days = [7]bool{true, true, true, true, true, true, true}
		}
		for _, d := range w.Days {
			wd, ok := weekdays[strings.ToLower(d)]
			if !ok {
				errs = append(errs, fmt.Errorf("schedule.windows[%d]: day %q: mon … sun", i, d))
				continue
			}
			w.days[wd] = true
		}
	}
	return errors.Join(errs...)
}

// Open says whether the host accepts new jobs at t.
func (s *Schedule) Open(t time.Time) bool {
	if s == nil {
		return true
	}
	t = t.In(s.loc)
	now := t.Hour()*60 + t.Minute()
	today, yesterday := t.Weekday(), t.AddDate(0, 0, -1).Weekday()
	for _, w := range s.Windows {
		switch {
		case w.from == w.to:
			if w.days[today] {
				return true
			}
		case w.from < w.to:
			if w.days[today] && now >= w.from && now < w.to {
				return true
			}
		default: // past midnight
			if (w.days[today] && now >= w.from) || (w.days[yesterday] && now < w.to) {
				return true
			}
		}
	}
	return false
}

// Next returns the next time after t at which Open changes, at most 8 days ahead (a schedule
// that never changes returns t plus 8 days).
func (s *Schedule) Next(t time.Time) time.Time {
	open := s.Open(t)
	step := t.Truncate(time.Minute).Add(time.Minute)
	limit := t.Add(8 * 24 * time.Hour)
	for ; step.Before(limit); step = step.Add(time.Minute) {
		if s.Open(step) != open {
			return step
		}
	}
	return limit
}
