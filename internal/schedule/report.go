package schedule

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// ReportFilter narrows a report. From and To are local dates (YYYY-MM-DD),
// inclusive, at most 92 days apart.
type ReportFilter struct {
	From       string
	To         string
	RoleCode   string
	TemplateID *uuid.UUID
	UserID     *uuid.UUID
}

// Counts of occurrences by status. Pending ones (upcoming, open, overdue)
// aren't finished yet and don't count towards the rate.
type Counts struct {
	Expected int `json:"expected"`
	Done     int `json:"done"`
	Late     int `json:"late"`
	Missed   int `json:"missed"`
	Pending  int `json:"pending"`
	// CompletionRate is (done + late) / finished occurrences; null when none have finished.
	CompletionRate *float64 `json:"completion_rate"`
}

func (c *Counts) add(status string) {
	c.Expected++
	switch status {
	case StatusDone:
		c.Done++
	case StatusLate:
		c.Late++
	case StatusMissed:
		c.Missed++
	default:
		c.Pending++
	}
}

func (c *Counts) finish() {
	if n := c.Done + c.Late + c.Missed; n > 0 {
		r := float64(c.Done+c.Late) / float64(n)
		r = float64(int(r*10000+0.5)) / 10000
		c.CompletionRate = &r
	}
}

// CompletionRow is one schedule on one local date.
type CompletionRow struct {
	Date       string      `json:"date"`
	ScheduleID uuid.UUID   `json:"schedule_id"`
	Template   TemplateRef `json:"template"`
	Role       RoleRef     `json:"role"`
	DueAt      string      `json:"due_at"` // HH:MM local
	Counts
}

type Completion struct {
	Rows   []CompletionRow `json:"rows"`
	Totals Counts          `json:"totals"`
}

type UserRef struct {
	ID    uuid.UUID `json:"id"`
	Email string    `json:"email"`
	Name  string    `json:"name"`
}

// MissedRow is one occurrence a user missed.
type MissedRow struct {
	Date       string      `json:"date"`
	ScheduleID uuid.UUID   `json:"schedule_id"`
	Template   TemplateRef `json:"template"`
	Role       RoleRef     `json:"role"`
	User       UserRef     `json:"user"`
	DueAt      time.Time   `json:"due_at"`
}

func (s *Service) reportEntries(ctx context.Context, f ReportFilter, fn func(Entry)) error {
	from, to, err := parseRange(f.From, f.To)
	if err != nil {
		return err
	}
	scheds, err := s.repo.List(ctx, Filter{RoleCode: f.RoleCode, TemplateID: f.TemplateID, Running: true})
	if err != nil {
		return err
	}
	return s.evaluate(ctx, scheds, f.UserID, from, to, fn)
}

// Completion counts, for each date and schedule, how many occurrences were
// done, late, missed or still pending. It uses the schedules running now and
// the users active now, so changes to either rewrite past days.
func (s *Service) Completion(ctx context.Context, f ReportFilter) (*Completion, error) {
	type key struct {
		date string
		id   uuid.UUID
	}
	rows := map[key]*CompletionRow{}
	out := &Completion{Rows: []CompletionRow{}}
	err := s.reportEntries(ctx, f, func(e Entry) {
		k := key{e.Occ.Date, e.Schedule.ID}
		r, ok := rows[k]
		if !ok {
			r = &CompletionRow{Date: e.Occ.Date, ScheduleID: e.Schedule.ID, Template: e.Schedule.Template,
				Role: e.Schedule.Role, DueAt: e.Schedule.DueAt}
			rows[k] = r
		}
		r.add(e.Status)
		out.Totals.add(e.Status)
	})
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		r.finish()
		out.Rows = append(out.Rows, *r)
	}
	out.Totals.finish()
	slices.SortFunc(out.Rows, func(a, b CompletionRow) int {
		return compare(a.Date, b.Date, a.DueAt, b.DueAt, a.Template.Name, b.Template.Name, a.ScheduleID.String(), b.ScheduleID.String())
	})
	return out, nil
}

// Missed lists every missed occurrence, by date.
func (s *Service) Missed(ctx context.Context, f ReportFilter) ([]MissedRow, error) {
	out := []MissedRow{}
	err := s.reportEntries(ctx, f, func(e Entry) {
		if e.Status != StatusMissed {
			return
		}
		out = append(out, MissedRow{
			Date: e.Occ.Date, ScheduleID: e.Schedule.ID, Template: e.Schedule.Template, Role: e.Schedule.Role,
			User:  UserRef{ID: e.User.ID, Email: e.User.Email, Name: e.User.Name},
			DueAt: e.Occ.Due.UTC(),
		})
	})
	slices.SortFunc(out, func(a, b MissedRow) int {
		return compare(a.Date, b.Date, a.Template.Name, b.Template.Name, a.User.Email, b.User.Email)
	})
	return out, err
}

// compare orders by pairs of strings: compare(a1, b1, a2, b2, …).
func compare(pairs ...string) int {
	for i := 0; i+1 < len(pairs); i += 2 {
		if c := strings.Compare(pairs[i], pairs[i+1]); c != 0 {
			return c
		}
	}
	return 0
}
