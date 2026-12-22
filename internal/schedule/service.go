package schedule

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/yourorg/checkin-api/internal/apperr"
	"github.com/yourorg/checkin-api/internal/audit"
	"github.com/yourorg/checkin-api/internal/db"
	"github.com/yourorg/checkin-api/internal/user"
)

const maxReportDays = 92

type Service struct {
	pool *pgxpool.Pool
	repo Repo
	now  func() time.Time
}

func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool, repo: NewRepo(pool), now: time.Now}
}

// --- admin ---

func (s *Service) List(ctx context.Context, f Filter) ([]Schedule, error) {
	return s.repo.List(ctx, f)
}

func (s *Service) Get(ctx context.Context, id uuid.UUID) (*Schedule, error) {
	out, err := s.repo.Get(ctx, id)
	if db.IsNotFound(err) {
		return nil, apperr.ErrNotFound
	}
	return out, err
}

func (s *Service) Create(ctx context.Context, actor *user.User, in Input) (*Schedule, error) {
	next, errs := in.apply(newSchedule())
	if in.TemplateID == nil {
		errs["template_id"] = "is required"
	}
	if len(errs) > 0 {
		return nil, apperr.ErrValidation.WithDetails(errs)
	}
	id := uuid.Must(uuid.NewV7())
	var out *Schedule
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		repo := s.repo.WithQ(tx)
		if err := repo.Insert(ctx, id, *in.TemplateID, next, actor.ID); db.IsForeignKeyViolation(err) {
			return apperr.ErrValidation.WithDetails(map[string]string{"template_id": "unknown template"})
		} else if err != nil {
			return err
		}
		var err error
		if out, err = repo.Get(ctx, id); err != nil {
			return err
		}
		return audit.Log(ctx, tx, &actor.ID, "schedule.create", "schedule", id.String(), out)
	})
	return out, err
}

func (s *Service) Update(ctx context.Context, actor *user.User, id uuid.UUID, in Input) (*Schedule, error) {
	var out *Schedule
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		repo := s.repo.WithQ(tx)
		cur, err := repo.Get(ctx, id)
		if db.IsNotFound(err) {
			return apperr.ErrNotFound
		} else if err != nil {
			return err
		}
		next, errs := in.apply(*cur)
		if in.TemplateID != nil && *in.TemplateID != cur.Template.ID {
			errs["template_id"] = "can't be changed; create a new schedule"
		}
		if len(errs) > 0 {
			return apperr.ErrValidation.WithDetails(errs)
		}
		if err := repo.Update(ctx, next); err != nil {
			return err
		}
		if out, err = repo.Get(ctx, id); err != nil {
			return err
		}
		return audit.Log(ctx, tx, &actor.ID, "schedule.update", "schedule", id.String(), in)
	})
	return out, err
}

// --- evaluation ---

// Entry is one occurrence of a schedule for one user, and how it went.
type Entry struct {
	Schedule *Schedule
	User     member
	Occ      Occurrence
	Status   string
	Checkin  *checkinAt
}

// evaluate calls fn for every occurrence of the schedules between the local
// dates from and to (inclusive) for each active user of their roles (or only
// userID). Occurrences that ended before the schedule or the user existed
// are skipped.
func (s *Service) evaluate(ctx context.Context, scheds []Schedule, userID *uuid.UUID, from, to time.Time, fn func(Entry)) error {
	now := s.now()
	tz := zones{}
	members := map[uuid.UUID][]member{}
	for i := range scheds {
		sc := &scheds[i]
		ms, ok := members[sc.Role.ID]
		if !ok {
			var err error
			if ms, err = s.repo.Members(ctx, sc.Role.ID, userID); err != nil {
				return err
			}
			members[sc.Role.ID] = ms
		}
		if len(ms) == 0 {
			continue
		}
		// Wide enough for any time zone and grace period.
		cis, err := s.repo.Checkins(ctx, sc.Template.ID, from.Add(-48*time.Hour), to.Add(96*time.Hour), userID)
		if err != nil {
			return err
		}
		for _, m := range ms {
			loc := tz.get(m.Timezone)
			existed := sc.CreatedAt
			if m.CreatedAt.After(existed) {
				existed = m.CreatedAt
			}
			for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
				// Noon of that calendar date in the user's zone.
				day := time.Date(d.Year(), d.Month(), d.Day(), 12, 0, 0, 0, loc)
				occ, ok := sc.On(day, loc)
				if !ok || !occ.Closes.After(existed) {
					continue
				}
				status, ci := occ.Status(cis[m.ID], now)
				fn(Entry{Schedule: sc, User: m, Occ: occ, Status: status, Checkin: ci})
			}
		}
	}
	return nil
}

// Due is a schedule occurrence as the app shows it.
type Due struct {
	ScheduleID  uuid.UUID   `json:"schedule_id"`
	Template    TemplateRef `json:"template"`
	Date        string      `json:"date"`
	OpensAt     time.Time   `json:"opens_at"`
	DueAt       time.Time   `json:"due_at"`
	ClosesAt    time.Time   `json:"closes_at"`
	Status      string      `json:"status" enums:"upcoming,open,overdue,done,late,missed"`
	CheckinID   *uuid.UUID  `json:"checkin_id"`
	CheckedInAt *time.Time  `json:"checked_in_at"`
}

// MyDay lists what is due for actor on a local date ("" = today in their
// time zone), by due time.
func (s *Service) MyDay(ctx context.Context, actor *user.User, date string) ([]Due, error) {
	loc := zones{}.get(actor.Timezone)
	day := s.now().In(loc)
	if date != "" {
		var err error
		if day, err = time.ParseInLocation(dateLayout, date, loc); err != nil {
			return nil, apperr.ErrValidation.WithDetails(map[string]string{"date": "must be YYYY-MM-DD"})
		}
	}
	scheds, err := s.repo.List(ctx, Filter{RoleID: &actor.Role.ID, Running: true})
	if err != nil {
		return nil, err
	}
	out := []Due{}
	d := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
	err = s.evaluate(ctx, scheds, &actor.ID, d, d, func(e Entry) {
		item := Due{
			ScheduleID: e.Schedule.ID, Template: e.Schedule.Template, Date: e.Occ.Date,
			OpensAt: e.Occ.Opens, DueAt: e.Occ.Due, ClosesAt: e.Occ.Closes, Status: e.Status,
		}
		if e.Checkin != nil {
			item.CheckinID, item.CheckedInAt = &e.Checkin.ID, &e.Checkin.At
		}
		out = append(out, item)
	})
	slices.SortStableFunc(out, func(a, b Due) int { return a.DueAt.Compare(b.DueAt) })
	return out, err
}

// parseRange reads report dates: both required, from <= to, at most
// maxReportDays days.
func parseRange(from, to string) (time.Time, time.Time, error) {
	errs := map[string]string{}
	f, err := time.Parse(dateLayout, from)
	if err != nil {
		errs["from"] = "is required, YYYY-MM-DD"
	}
	t, err := time.Parse(dateLayout, to)
	if err != nil {
		errs["to"] = "is required, YYYY-MM-DD"
	}
	if len(errs) == 0 && t.Before(f) {
		errs["to"] = "must not be before from"
	}
	if len(errs) == 0 && t.Sub(f) >= maxReportDays*24*time.Hour {
		errs["to"] = "the range can be at most 92 days"
	}
	if len(errs) > 0 {
		return time.Time{}, time.Time{}, apperr.ErrValidation.WithDetails(errs)
	}
	return f, t, nil
}
