package checkin

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/yourorg/checkin-api/internal/apperr"
	"github.com/yourorg/checkin-api/internal/checklist"
	"github.com/yourorg/checkin-api/internal/db"
	"github.com/yourorg/checkin-api/internal/site"
	"github.com/yourorg/checkin-api/internal/storage"
	"github.com/yourorg/checkin-api/internal/user"
)

type Config struct {
	MaxFuture      time.Duration // device times further ahead are rejected
	LateAfter      time.Duration // received this long after creation → received_late
	MaxUploadBytes int64         // largest photo accepted
}

type Service struct {
	pool       *pgxpool.Pool
	repo       Repo
	checklists checklist.Repo
	sites      site.Repo
	store      storage.Storage
	cfg        Config
	now        func() time.Time
}

func NewService(pool *pgxpool.Pool, store storage.Storage, cfg Config) *Service {
	return &Service{pool: pool, repo: NewRepo(pool), checklists: checklist.NewRepo(pool), sites: site.NewRepo(pool), store: store, cfg: cfg, now: time.Now}
}

// hydrate loads the answers and photos of every check-in in cs.
func (s *Service) hydrate(ctx context.Context, repo Repo, cs []Checkin) error {
	if err := repo.AttachAnswers(ctx, cs); err != nil {
		return err
	}
	return repo.AttachAttachments(ctx, cs)
}

// Put creates or edits the check-in id for actor. See docs/OFFLINE_SYNC.md.
//
//   - New id: created at revision 1.
//   - Same content as stored (a retry): unchanged.
//   - base_revision equals the stored revision, or the edit's client_updated_at
//     is later than the stored one: updated; the replaced version goes to
//     checkin_revisions as "edited".
//   - Otherwise the edit is older than what the server has: it is kept in
//     checkin_revisions as "conflict_lost" and the result is conflict, with
//     the server's copy returned.
func (s *Service) Put(ctx context.Context, actor *user.User, id uuid.UUID, in PutInput, meta Meta) (string, *Checkin, error) {
	var (
		result string
		out    *Checkin
	)
	// Two first sends of the same new id can race; the loser sees a unique
	// violation and retries, finding the row this time.
	for attempt := 0; ; attempt++ {
		err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
			var err error
			result, out, err = s.put(ctx, tx, actor, id, in, meta)
			return err
		})
		if db.IsUniqueViolation(err) && attempt == 0 {
			continue
		}
		return result, out, err
	}
}

func (s *Service) put(ctx context.Context, tx pgx.Tx, actor *user.User, id uuid.UUID, in PutInput, meta Meta) (string, *Checkin, error) {
	repo := s.repo.WithQ(tx)
	now := s.now()

	cur, err := repo.Get(ctx, id, true)
	if db.IsNotFound(err) {
		cur = nil
	} else if err != nil {
		return "", nil, err
	}
	if cur != nil && cur.UserID != actor.ID {
		return "", nil, apperr.ErrForbidden
	}
	if cur != nil && in.TemplateID != cur.TemplateID {
		return "", nil, apperr.ErrValidation.WithDetails(map[string]string{"template_id": "can't be changed"})
	}

	tmpl, err := s.template(ctx, tx, in.TemplateID, actor)
	if err != nil {
		return "", nil, err
	}
	next, err := validate(in, tmpl, now, s.cfg.MaxFuture)
	if err != nil {
		return "", nil, err
	}
	skew := clockSkew(now, meta.DeviceTime)

	if cur == nil {
		c := &Checkin{
			ID: id, UserID: actor.ID, TemplateID: in.TemplateID,
			ServerReceivedAt: dbTime(now),
			ReceivedLate:     now.Sub(next.ClientCreatedAt) > s.cfg.LateAfter,
			ClockSkewSeconds: skew,
			DeviceID:         meta.DeviceID, AppVersion: meta.AppVersion,
		}
		apply(c, next)
		c.MediaComplete = mediaComplete(tmpl.Items, nil) // photos come after the check-in
		if err := s.locate(ctx, tx, c, tmpl.Geofence); err != nil {
			return "", nil, err
		}
		if err := repo.Insert(ctx, c); err != nil {
			return "", nil, err
		}
		if err := repo.ReplaceAnswers(ctx, id, next.Answers); err != nil {
			return "", nil, err
		}
		out, err := s.load(ctx, repo, id)
		return ResultCreated, out, err
	}

	cs := []Checkin{*cur}
	if err := s.hydrate(ctx, repo, cs); err != nil {
		return "", nil, err
	}
	cur = &cs[0]

	if sameContent(contentOf(cur), *next) {
		return ResultUnchanged, cur, nil
	}
	if !next.ClientCreatedAt.Equal(cur.ClientCreatedAt) {
		return "", nil, apperr.ErrValidation.WithDetails(map[string]string{"client_created_at": "can't be changed"})
	}
	if in.BaseRevision < 0 || in.BaseRevision > cur.Revision {
		return "", nil, apperr.ErrValidation.WithDetails(map[string]string{
			"base_revision": fmt.Sprintf("must be between 0 and the current revision (%d)", cur.Revision)})
	}

	if in.BaseRevision == cur.Revision || next.ClientUpdatedAt.After(cur.ClientUpdatedAt) {
		if err := repo.InsertRevision(ctx, id, cur.Revision, ReasonEdited, cur, actor.ID); err != nil {
			return "", nil, err
		}
		counts, err := repo.CountAttachments(ctx, id)
		if err != nil {
			return "", nil, err
		}
		c := *cur
		apply(&c, next)
		c.MediaComplete = mediaComplete(tmpl.Items, counts) // edits never touch photos
		c.ClockSkewSeconds = skew
		c.DeviceID, c.AppVersion = meta.DeviceID, meta.AppVersion
		if err := s.locate(ctx, tx, &c, tmpl.Geofence); err != nil {
			return "", nil, err
		}
		if err := repo.Update(ctx, &c); err != nil {
			return "", nil, err
		}
		if err := repo.ReplaceAnswers(ctx, id, next.Answers); err != nil {
			return "", nil, err
		}
		out, err := s.load(ctx, repo, id)
		return ResultUpdated, out, err
	}

	// The incoming edit is older than the server's copy: keep it, but don't apply it.
	lost := *cur
	apply(&lost, next)
	lost.Revision = in.BaseRevision
	lost.DeviceID, lost.AppVersion = meta.DeviceID, meta.AppVersion
	if err := repo.InsertRevision(ctx, id, in.BaseRevision, ReasonConflictLost, &lost, actor.ID); err != nil {
		return "", nil, err
	}
	return ResultConflict, cur, nil
}

// template loads a template with all its items, archived ones included, and
// checks it belongs to the actor's role. Inactive templates are accepted: the
// check-in may have been filled offline before the template was switched off.
func (s *Service) template(ctx context.Context, q db.Querier, id uuid.UUID, actor *user.User) (*checklist.Template, error) {
	repo := s.checklists.WithQ(q)
	t, err := repo.GetTemplate(ctx, id)
	if db.IsNotFound(err) || (err == nil && t.Role.ID != actor.Role.ID) {
		return nil, apperr.ErrValidation.WithDetails(map[string]string{"template_id": "is not a template for your role"})
	} else if err != nil {
		return nil, err
	}
	ts := []checklist.Template{*t}
	if err := repo.AttachItems(ctx, ts, true); err != nil {
		return nil, err
	}
	return &ts[0], nil
}

// locate records which active site c's location is at, and its geofence
// status. Being outside is flagged, never rejected: drivers check in where
// they are.
func (s *Service) locate(ctx context.Context, q db.Querier, c *Checkin, geofence bool) error {
	sites, err := s.sites.WithQ(q).List(ctx, true)
	if err != nil {
		return err
	}
	m := site.Locate(sites, c.Location.Lat, c.Location.Lng, c.Location.AccuracyM)
	c.Site, c.SiteDistanceM, c.GeofenceStatus = nil, m.DistanceM, m.Status(geofence)
	if m.Site != nil {
		c.Site = &SiteRef{ID: m.Site.ID, Name: m.Site.Name}
	}
	return nil
}

func apply(c *Checkin, n *content) {
	c.TemplateVersion = n.TemplateVersion
	c.Note = n.Note
	c.Location = n.Location
	c.ClientCreatedAt = n.ClientCreatedAt
	c.ClientUpdatedAt = n.ClientUpdatedAt
	c.Answers = n.Answers
}

// clockSkew is the server clock minus the device clock, in whole seconds.
func clockSkew(now time.Time, device *time.Time) *int {
	if device == nil {
		return nil
	}
	d := math.Round(now.Sub(*device).Seconds())
	if math.Abs(d) > maxClockSkewS {
		return nil
	}
	v := int(d)
	return &v
}

// SyncResult is the outcome for one item of a batch.
type SyncResult struct {
	ID       uuid.UUID     `json:"id"`
	Result   string        `json:"result" enums:"created,updated,unchanged,conflict,rejected"`
	Revision int           `json:"revision,omitempty"`
	Server   *Checkin      `json:"server,omitempty"` // conflict: the server's copy
	Error    *apperr.Error `json:"error,omitempty"`  // rejected
}

// Sync applies a batch of check-ins one by one, each in its own transaction,
// so one bad item doesn't hold back the others.
func (s *Service) Sync(ctx context.Context, actor *user.User, items []SyncItem, meta Meta) ([]SyncResult, error) {
	results := make([]SyncResult, 0, len(items))
	for _, it := range items {
		res, c, err := s.Put(ctx, actor, it.ID, it.PutInput, meta)
		r := SyncResult{ID: it.ID, Result: res}
		switch {
		case err != nil:
			var ae *apperr.Error
			if !errors.As(err, &ae) {
				return nil, err // database trouble: fail the request so the client retries
			}
			r.Result, r.Error = ResultRejected, ae
		case res == ResultConflict:
			r.Revision, r.Server = c.Revision, c
		default:
			r.Revision = c.Revision
		}
		results = append(results, r)
	}
	return results, nil
}

// Get returns one of actor's check-ins with its answers.
func (s *Service) Get(ctx context.Context, actor *user.User, id uuid.UUID) (*Checkin, error) {
	c, err := s.load(ctx, s.repo, id)
	if db.IsNotFound(err) || (err == nil && c.UserID != actor.ID) {
		return nil, apperr.ErrNotFound
	}
	return c, err
}

func (s *Service) load(ctx context.Context, repo Repo, id uuid.UUID) (*Checkin, error) {
	c, err := repo.Get(ctx, id, false)
	if err != nil {
		return nil, err
	}
	cs := []Checkin{*c}
	if err := s.hydrate(ctx, repo, cs); err != nil {
		return nil, err
	}
	return &cs[0], nil
}

// Revisions returns the earlier versions of one of actor's check-ins.
func (s *Service) Revisions(ctx context.Context, actor *user.User, id uuid.UUID) ([]Revision, error) {
	if _, err := s.Get(ctx, actor, id); err != nil {
		return nil, err
	}
	return s.repo.ListRevisions(ctx, id)
}

// ChangedPage is one page of a delta sync.
type ChangedPage struct {
	Checkins   []Checkin
	NextCursor string    // "" on the last page
	ServerTime time.Time // pass as updated_since on the next sync
}

// ListChanged returns actor's check-ins changed after since, a page at a time.
//
// ServerTime is the request time minus a short overlap: a write still
// committing while this read runs gets an updated_at just before the read, and
// would otherwise be skipped by the next sync. The overlap means a client may
// receive a check-in it already has again, which is harmless.
func (s *Service) ListChanged(ctx context.Context, actor *user.User, since *time.Time, cursor string, limit int) (*ChangedPage, error) {
	serverTime := s.now().UTC().Add(-syncOverlap)
	if limit <= 0 || limit > maxLimit {
		limit = defaultLimit
	}
	var after *Cursor
	if cursor != "" {
		c, err := decodeCursor(cursor)
		if err != nil {
			return nil, apperr.ErrValidation.WithDetails(map[string]string{"cursor": "is invalid"})
		}
		after = c
	}
	cs, err := s.repo.ListChanged(ctx, actor.ID, since, after, limit+1)
	if err != nil {
		return nil, err
	}
	page := &ChangedPage{ServerTime: serverTime.Truncate(time.Microsecond)}
	if len(cs) > limit {
		cs = cs[:limit]
		last := cs[len(cs)-1]
		page.NextCursor = encodeCursor(Cursor{UpdatedAt: last.UpdatedAt, ID: last.ID})
	}
	if err := s.hydrate(ctx, s.repo, cs); err != nil {
		return nil, err
	}
	page.Checkins = cs
	return page, nil
}

func encodeCursor(c Cursor) string {
	return base64.RawURLEncoding.EncodeToString([]byte(c.UpdatedAt.UTC().Format(time.RFC3339Nano) + "|" + c.ID.String()))
}

func decodeCursor(s string) (*Cursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, err
	}
	ts, id, ok := strings.Cut(string(b), "|")
	if !ok {
		return nil, fmt.Errorf("bad cursor")
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return nil, err
	}
	uid, err := uuid.Parse(id)
	if err != nil {
		return nil, err
	}
	return &Cursor{UpdatedAt: t, ID: uid}, nil
}
