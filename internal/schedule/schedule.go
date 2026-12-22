// Package schedule says when checklist templates are due, reminds users
// before a check-in is due, tells them when they missed one, and reports
// completion. Every time is in the user's own time zone (users.timezone).
package schedule

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
)

// Occurrence statuses.
const (
	StatusUpcoming = "upcoming" // not open yet
	StatusOpen     = "open"     // open, not due yet
	StatusOverdue  = "overdue"  // past due, still within the grace period
	StatusDone     = "done"     // checked in by the due time
	StatusLate     = "late"     // checked in during the grace period
	StatusMissed   = "missed"   // no check-in by the end of the grace period
)

const (
	dateLayout   = "2006-01-02"
	maxGraceMin  = 1440
	maxRemindMin = 1440
)

type TemplateRef struct {
	ID       uuid.UUID `json:"id"`
	Name     string    `json:"name"`
	IsActive bool      `json:"is_active"`
}

type RoleRef struct {
	ID   uuid.UUID `json:"id"`
	Code string    `json:"code"`
	Name string    `json:"name"`
}

// Schedule makes a template due for every active user of its role on the
// given days. A check-in made between opens_at and due_at is done; up to
// grace_minutes after due_at it is late; after that the day is missed.
type Schedule struct {
	ID                  uuid.UUID   `json:"id"`
	Template            TemplateRef `json:"template"`
	Role                RoleRef     `json:"role"`
	DaysOfWeek          []int       `json:"days_of_week"` // ISO: 1 = Monday … 7 = Sunday
	OpensAt             string      `json:"opens_at"`     // HH:MM, user's local time
	DueAt               string      `json:"due_at"`       // HH:MM, user's local time
	RemindBeforeMinutes int         `json:"remind_before_minutes"`
	GraceMinutes        int         `json:"grace_minutes"`
	NotifyMissed        bool        `json:"notify_missed"`
	IsActive            bool        `json:"is_active"`
	CreatedAt           time.Time   `json:"created_at"`
	UpdatedAt           time.Time   `json:"updated_at"`
}

// Input creates a schedule or changes one (only the fields sent; template_id
// can't be changed).
type Input struct {
	TemplateID          *uuid.UUID `json:"template_id"`
	DaysOfWeek          []int      `json:"days_of_week"`          // default every day
	OpensAt             *string    `json:"opens_at"`              // default 00:00
	DueAt               *string    `json:"due_at"`                // required
	RemindBeforeMinutes *int       `json:"remind_before_minutes"` // default 30; 0 = no reminder
	GraceMinutes        *int       `json:"grace_minutes"`         // default 60
	NotifyMissed        *bool      `json:"notify_missed"`         // default true
	IsActive            *bool      `json:"is_active"`             // default true
}

// apply returns s with the fields of in that were sent, and the field errors.
func (in Input) apply(s Schedule) (Schedule, map[string]string) {
	errs := map[string]string{}
	if in.DaysOfWeek != nil {
		days := slices.Clone(in.DaysOfWeek)
		slices.Sort(days)
		days = slices.Compact(days)
		if len(days) == 0 || days[0] < 1 || days[len(days)-1] > 7 {
			errs["days_of_week"] = "must be 1 (Monday) to 7 (Sunday), at least one"
		}
		s.DaysOfWeek = days
	}
	if in.OpensAt != nil {
		s.OpensAt = *in.OpensAt
	}
	if in.DueAt != nil {
		s.DueAt = *in.DueAt
	}
	opens, okOpens := parseClock(s.OpensAt)
	due, okDue := parseClock(s.DueAt)
	if !okOpens {
		errs["opens_at"] = "must be a time HH:MM"
	}
	if !okDue {
		errs["due_at"] = "is required, a time HH:MM"
	}
	if okOpens && okDue && due <= opens {
		errs["due_at"] = "must be after opens_at"
	}
	if okOpens {
		s.OpensAt = formatClock(opens)
	}
	if okDue {
		s.DueAt = formatClock(due)
	}
	if in.RemindBeforeMinutes != nil {
		s.RemindBeforeMinutes = *in.RemindBeforeMinutes
	}
	if s.RemindBeforeMinutes < 0 || s.RemindBeforeMinutes > maxRemindMin {
		errs["remind_before_minutes"] = fmt.Sprintf("must be between 0 (no reminder) and %d", maxRemindMin)
	}
	if in.GraceMinutes != nil {
		s.GraceMinutes = *in.GraceMinutes
	}
	if s.GraceMinutes < 0 || s.GraceMinutes > maxGraceMin {
		errs["grace_minutes"] = fmt.Sprintf("must be between 0 and %d", maxGraceMin)
	}
	if in.NotifyMissed != nil {
		s.NotifyMissed = *in.NotifyMissed
	}
	if in.IsActive != nil {
		s.IsActive = *in.IsActive
	}
	return s, errs
}

// newSchedule is the defaults a created schedule starts from.
func newSchedule() Schedule {
	return Schedule{
		DaysOfWeek: []int{1, 2, 3, 4, 5, 6, 7}, OpensAt: "00:00",
		RemindBeforeMinutes: 30, GraceMinutes: 60, NotifyMissed: true, IsActive: true,
	}
}

var clockRe = regexp.MustCompile(`^([01]?\d|2[0-3]):([0-5]\d)$`)

// parseClock reads "8:00" or "08:00" as minutes after midnight.
func parseClock(s string) (int, bool) {
	m := clockRe.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	h, _ := strconv.Atoi(m[1])
	mm, _ := strconv.Atoi(m[2])
	return h*60 + mm, true
}

func formatClock(min int) string { return fmt.Sprintf("%02d:%02d", min/60, min%60) }

// --- occurrences ---

// Occurrence is one day's instance of a schedule for one user.
type Occurrence struct {
	Date     string    // local date, YYYY-MM-DD
	Opens    time.Time // start of the window
	Due      time.Time
	Closes   time.Time // due + grace: after this the day is missed
	RemindAt time.Time // due - remind_before (only used when that is > 0)
}

// On returns the schedule's occurrence on the local date of day in loc, if
// the schedule runs that weekday.
func (s Schedule) On(day time.Time, loc *time.Location) (Occurrence, bool) {
	day = day.In(loc)
	if !slices.Contains(s.DaysOfWeek, isoWeekday(day)) {
		return Occurrence{}, false
	}
	opens, _ := parseClock(s.OpensAt)
	due, _ := parseClock(s.DueAt)
	at := func(min int) time.Time {
		return time.Date(day.Year(), day.Month(), day.Day(), min/60, min%60, 0, 0, loc)
	}
	o := Occurrence{Date: day.Format(dateLayout), Opens: at(opens), Due: at(due)}
	o.Closes = o.Due.Add(time.Duration(s.GraceMinutes) * time.Minute)
	o.RemindAt = o.Due.Add(-time.Duration(s.RemindBeforeMinutes) * time.Minute)
	return o, true
}

func isoWeekday(t time.Time) int {
	if wd := int(t.Weekday()); wd != 0 {
		return wd
	}
	return 7
}

// checkinAt is when a check-in was made (its device time).
type checkinAt struct {
	ID uuid.UUID
	At time.Time
}

// Status is the occurrence's status at now, given the user's check-ins for
// the template, and the check-in that completed it, if any.
func (o Occurrence) Status(checkins []checkinAt, now time.Time) (string, *checkinAt) {
	var done, late *checkinAt
	for i := range checkins {
		c := &checkins[i]
		switch {
		case c.At.Before(o.Opens) || c.At.After(o.Closes):
		case !c.At.After(o.Due):
			if done == nil || c.At.Before(done.At) {
				done = c
			}
		default:
			if late == nil || c.At.Before(late.At) {
				late = c
			}
		}
	}
	switch {
	case done != nil:
		return StatusDone, done
	case late != nil:
		return StatusLate, late
	case now.Before(o.Opens):
		return StatusUpcoming, nil
	case !now.After(o.Due):
		return StatusOpen, nil
	case !now.After(o.Closes):
		return StatusOverdue, nil
	default:
		return StatusMissed, nil
	}
}

// Finished reports whether the status can no longer change by waiting.
func Finished(status string) bool {
	return status == StatusDone || status == StatusLate || status == StatusMissed
}

// zones caches time zones; users.timezone is validated when it is set.
type zones map[string]*time.Location

func (z zones) get(name string) *time.Location {
	if loc, ok := z[name]; ok {
		return loc
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		loc = time.UTC
	}
	z[name] = loc
	return loc
}
