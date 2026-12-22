package schedule

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func ptr[T any](v T) *T { return &v }

var bangkok, _ = time.LoadLocation("Asia/Bangkok")

func TestInputDefaultsAndValidation(t *testing.T) {
	s, errs := Input{DueAt: ptr("8:00")}.apply(newSchedule())
	if len(errs) != 0 || s.DueAt != "08:00" || s.OpensAt != "00:00" || len(s.DaysOfWeek) != 7 ||
		s.RemindBeforeMinutes != 30 || s.GraceMinutes != 60 || !s.NotifyMissed || !s.IsActive {
		t.Fatalf("%+v %v", s, errs)
	}
	s, errs = Input{DueAt: ptr("08:00"), DaysOfWeek: []int{5, 1, 1, 3}}.apply(newSchedule())
	if len(errs) != 0 || len(s.DaysOfWeek) != 3 || s.DaysOfWeek[0] != 1 || s.DaysOfWeek[2] != 5 {
		t.Fatalf("days sorted and deduplicated: %v %v", s.DaysOfWeek, errs)
	}
	for name, tc := range map[string]struct {
		in    Input
		field string
	}{
		"no due":       {Input{}, "due_at"},
		"bad time":     {Input{DueAt: ptr("25:00")}, "due_at"},
		"due <= opens": {Input{DueAt: ptr("07:00"), OpensAt: ptr("07:00")}, "due_at"},
		"day 0":        {Input{DueAt: ptr("08:00"), DaysOfWeek: []int{0}}, "days_of_week"},
		"no days":      {Input{DueAt: ptr("08:00"), DaysOfWeek: []int{}}, "days_of_week"},
		"grace":        {Input{DueAt: ptr("08:00"), GraceMinutes: ptr(-1)}, "grace_minutes"},
		"remind":       {Input{DueAt: ptr("08:00"), RemindBeforeMinutes: ptr(2000)}, "remind_before_minutes"},
	} {
		if _, errs := tc.in.apply(newSchedule()); errs[tc.field] == "" {
			t.Errorf("%s: want error on %s, got %v", name, tc.field, errs)
		}
	}
}

func weekdays() Schedule {
	s, _ := Input{DueAt: ptr("08:00"), OpensAt: ptr("05:00"), DaysOfWeek: []int{1, 2, 3, 4, 5}}.apply(newSchedule())
	return s
}

func TestOn(t *testing.T) {
	s := weekdays()
	// Tuesday 22 Dec 2026, in Bangkok (UTC+7).
	o, ok := s.On(time.Date(2026, 12, 22, 12, 0, 0, 0, bangkok), bangkok)
	if !ok || o.Date != "2026-12-22" {
		t.Fatalf("%+v %v", o, ok)
	}
	if !o.Due.Equal(time.Date(2026, 12, 22, 1, 0, 0, 0, time.UTC)) || !o.Closes.Equal(o.Due.Add(time.Hour)) ||
		!o.RemindAt.Equal(o.Due.Add(-30*time.Minute)) || !o.Opens.Equal(o.Due.Add(-3*time.Hour)) {
		t.Fatalf("times: %+v", o)
	}
	if _, ok := s.On(time.Date(2026, 12, 27, 12, 0, 0, 0, bangkok), bangkok); ok {
		t.Fatal("Sunday is not scheduled")
	}
}

func TestStatus(t *testing.T) {
	o, _ := weekdays().On(time.Date(2026, 12, 22, 12, 0, 0, 0, bangkok), bangkok)
	at := func(h, m int) time.Time { return time.Date(2026, 12, 22, h, m, 0, 0, bangkok) }
	ci := func(h, m int) []checkinAt { return []checkinAt{{ID: uuid.New(), At: at(h, m)}} }
	for name, tc := range map[string]struct {
		checkins []checkinAt
		now      time.Time
		want     string
	}{
		"before opening":            {nil, at(4, 0), StatusUpcoming},
		"open":                      {nil, at(7, 0), StatusOpen},
		"overdue":                   {nil, at(8, 30), StatusOverdue},
		"missed":                    {nil, at(9, 1), StatusMissed},
		"done":                      {ci(7, 45), at(9, 30), StatusDone},
		"done exactly at due":       {ci(8, 0), at(9, 30), StatusDone},
		"late":                      {ci(8, 40), at(9, 30), StatusLate},
		"too early doesn't count":   {ci(4, 59), at(9, 30), StatusMissed},
		"too late doesn't count":    {ci(9, 5), at(9, 30), StatusMissed},
		"on time beats late":        {append(ci(8, 40), ci(7, 0)...), at(9, 30), StatusDone},
		"yesterday's doesn't count": {[]checkinAt{{At: at(7, 0).AddDate(0, 0, -1)}}, at(9, 30), StatusMissed},
	} {
		if got, _ := o.Status(tc.checkins, tc.now); got != tc.want {
			t.Errorf("%s: got %s, want %s", name, got, tc.want)
		}
	}
}

func TestNoticeKind(t *testing.T) {
	s := weekdays()
	o, _ := s.On(time.Date(2026, 12, 22, 12, 0, 0, 0, bangkok), bangkok)
	at := func(h, m int) time.Time { return time.Date(2026, 12, 22, h, m, 0, 0, bangkok) }
	kind := func(sc Schedule, cis []checkinAt, now time.Time) string {
		status, ci := o.Status(cis, now)
		return noticeKind(Entry{Schedule: &sc, Occ: o, Status: status, Checkin: ci}, now)
	}
	if k := kind(s, nil, at(7, 29)); k != "" {
		t.Errorf("before remind time: %q", k)
	}
	if k := kind(s, nil, at(7, 30)); k != kindReminder {
		t.Errorf("at remind time: %q", k)
	}
	if k := kind(s, nil, at(8, 59)); k != kindReminder {
		t.Errorf("overdue still gets the reminder if it wasn't sent: %q", k)
	}
	if k := kind(s, []checkinAt{{At: at(7, 0)}}, at(7, 45)); k != "" {
		t.Errorf("done: %q", k)
	}
	if k := kind(s, nil, at(9, 1)); k != kindMissed {
		t.Errorf("missed: %q", k)
	}
	if k := kind(s, nil, at(21, 2)); k != "" {
		t.Errorf("missed notice too late (server was down): %q", k)
	}
	quiet := s
	quiet.RemindBeforeMinutes, quiet.NotifyMissed = 0, false
	if kind(quiet, nil, at(7, 45)) != "" || kind(quiet, nil, at(9, 30)) != "" {
		t.Error("reminders and missed notices can be turned off")
	}
}

func TestMessage(t *testing.T) {
	s := weekdays()
	s.Template.Name = "Pre-trip check"
	o, _ := s.On(time.Date(2026, 12, 22, 12, 0, 0, 0, bangkok), bangkok)
	e := Entry{Schedule: &s, Occ: o}
	m := message(e, kindReminder, o.Due.Add(-30*time.Minute))
	if m.Type != TypeReminder || m.Title != "Check-in due: Pre-trip check" || m.Body != "Due at 08:00 today." ||
		m.Data["date"] != "2026-12-22" || m.Data["due_at"] != "2026-12-22T01:00:00Z" {
		t.Fatalf("%+v", m)
	}
	if m := message(e, kindReminder, o.Due.Add(10*time.Minute)); !strings.Contains(m.Body, "until 09:00") {
		t.Fatalf("overdue body: %q", m.Body)
	}
	if m := message(e, kindMissed, o.Closes.Add(time.Minute)); m.Type != TypeMissed || m.Body != "It was due at 08:00 on Tue 22 Dec." {
		t.Fatalf("%+v", m)
	}
}

func TestCounts(t *testing.T) {
	var c Counts
	for _, s := range []string{StatusDone, StatusDone, StatusLate, StatusMissed, StatusOpen} {
		c.add(s)
	}
	c.finish()
	if c.Expected != 5 || c.Pending != 1 || c.CompletionRate == nil || *c.CompletionRate != 0.75 {
		t.Fatalf("%+v", c)
	}
	var none Counts
	none.add(StatusUpcoming)
	if none.finish(); none.CompletionRate != nil {
		t.Fatal("no rate until something finished")
	}
}

func TestParseRange(t *testing.T) {
	if _, _, err := parseRange("2026-12-01", "2026-12-31"); err != nil {
		t.Fatal(err)
	}
	for _, r := range [][2]string{{"", "2026-12-01"}, {"2026-12-02", "2026-12-01"}, {"2026-01-01", "2026-12-31"}} {
		if _, _, err := parseRange(r[0], r[1]); err == nil {
			t.Errorf("%v should fail", r)
		}
	}
}
