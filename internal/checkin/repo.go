package checkin

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/yourorg/checkin-api/internal/db"
)

// Repo is the Postgres access layer for check-ins.
type Repo struct{ q db.Querier }

func NewRepo(q db.Querier) Repo { return Repo{q: q} }

// WithQ returns a Repo bound to q (typically a transaction).
func (r Repo) WithQ(q db.Querier) Repo { return Repo{q: q} }

const checkinColumns = `id, user_id, template_id, template_version, revision, note,
	lat, lng, accuracy_m, location_at, is_mocked_location,
	client_created_at, client_updated_at, server_received_at,
	media_complete, received_late, clock_skew_seconds, device_id, app_version, created_at, updated_at,
	site_id, (SELECT s.name FROM sites s WHERE s.id = checkins.site_id), site_distance_m, geofence_status`

// scanCheckin reads checkinColumns, then any extra columns into extra.
func scanCheckin(row pgx.Row, extra ...any) (*Checkin, error) {
	var (
		c        Checkin
		siteID   *uuid.UUID
		siteName *string
	)
	dest := []any{&c.ID, &c.UserID, &c.TemplateID, &c.TemplateVersion, &c.Revision, &c.Note,
		&c.Location.Lat, &c.Location.Lng, &c.Location.AccuracyM, &c.Location.CapturedAt, &c.Location.IsMocked,
		&c.ClientCreatedAt, &c.ClientUpdatedAt, &c.ServerReceivedAt,
		&c.MediaComplete, &c.ReceivedLate, &c.ClockSkewSeconds, &c.DeviceID, &c.AppVersion, &c.CreatedAt, &c.UpdatedAt,
		&siteID, &siteName, &c.SiteDistanceM, &c.GeofenceStatus}
	err := row.Scan(append(dest, extra...)...)
	if err != nil {
		return nil, err
	}
	if siteID != nil && siteName != nil {
		c.Site = &SiteRef{ID: *siteID, Name: *siteName}
	}
	for _, t := range []*time.Time{&c.Location.CapturedAt, &c.ClientCreatedAt, &c.ClientUpdatedAt,
		&c.ServerReceivedAt, &c.CreatedAt, &c.UpdatedAt} {
		*t = t.UTC()
	}
	c.Answers = []Answer{}
	c.Attachments = []Attachment{}
	return &c, nil
}

// Get returns a check-in without answers. lock holds its row until the
// transaction ends.
func (r Repo) Get(ctx context.Context, id uuid.UUID, lock bool) (*Checkin, error) {
	q := `SELECT ` + checkinColumns + ` FROM checkins WHERE id = $1`
	if lock {
		q += ` FOR UPDATE`
	}
	return scanCheckin(r.q.QueryRow(ctx, q, id))
}

// AttachAnswers loads the answers of every check-in in cs, sorted by item id.
func (r Repo) AttachAnswers(ctx context.Context, cs []Checkin) error {
	if len(cs) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, len(cs))
	index := make(map[uuid.UUID]int, len(cs))
	for i := range cs {
		ids[i] = cs[i].ID
		index[cs[i].ID] = i
	}
	rows, err := r.q.Query(ctx, `
		SELECT checkin_id, item_id, item_snapshot, value FROM checkin_answers
		WHERE checkin_id = ANY($1)`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			checkinID uuid.UUID
			a         Answer
			snap, val []byte
		)
		if err := rows.Scan(&checkinID, &a.ItemID, &snap, &val); err != nil {
			return err
		}
		if err := json.Unmarshal(snap, &a.Item); err != nil {
			return fmt.Errorf("answer %s/%s snapshot: %w", checkinID, a.ItemID, err)
		}
		// jsonb re-encodes values; canonicalise so retries compare equal.
		if _, a.Value, err = decodeValue(val); err != nil {
			return fmt.Errorf("answer %s/%s value: %w", checkinID, a.ItemID, err)
		}
		i := index[checkinID]
		cs[i].Answers = append(cs[i].Answers, a)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range cs {
		slices.SortFunc(cs[i].Answers, func(a, b Answer) int { return strings.Compare(a.ItemID.String(), b.ItemID.String()) })
	}
	return nil
}

// Insert writes a new check-in (revision 1) without its answers.
func (r Repo) Insert(ctx context.Context, c *Checkin) error {
	_, err := r.q.Exec(ctx, `
		INSERT INTO checkins (id, user_id, template_id, template_version, revision, note,
			lat, lng, accuracy_m, location_at, is_mocked_location,
			client_created_at, client_updated_at, server_received_at,
			media_complete, received_late, clock_skew_seconds, device_id, app_version,
			site_id, site_distance_m, geofence_status)
		VALUES ($1, $2, $3, $4, 1, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21)`,
		c.ID, c.UserID, c.TemplateID, c.TemplateVersion, c.Note,
		c.Location.Lat, c.Location.Lng, c.Location.AccuracyM, c.Location.CapturedAt, c.Location.IsMocked,
		c.ClientCreatedAt, c.ClientUpdatedAt, c.ServerReceivedAt,
		c.MediaComplete, c.ReceivedLate, c.ClockSkewSeconds, c.DeviceID, c.AppVersion,
		siteIDOf(c), c.SiteDistanceM, c.GeofenceStatus)
	return err
}

// Update writes an accepted edit and increments the revision.
func (r Repo) Update(ctx context.Context, c *Checkin) error {
	_, err := r.q.Exec(ctx, `
		UPDATE checkins SET
			template_version = $2, note = $3,
			lat = $4, lng = $5, accuracy_m = $6, location_at = $7, is_mocked_location = $8,
			client_updated_at = $9, media_complete = $10,
			clock_skew_seconds = COALESCE($11, clock_skew_seconds),
			device_id = $12, app_version = $13,
			site_id = $14, site_distance_m = $15, geofence_status = $16,
			revision = revision + 1
		WHERE id = $1`,
		c.ID, c.TemplateVersion, c.Note,
		c.Location.Lat, c.Location.Lng, c.Location.AccuracyM, c.Location.CapturedAt, c.Location.IsMocked,
		c.ClientUpdatedAt, c.MediaComplete, c.ClockSkewSeconds, c.DeviceID, c.AppVersion,
		siteIDOf(c), c.SiteDistanceM, c.GeofenceStatus)
	return err
}

func siteIDOf(c *Checkin) *uuid.UUID {
	if c.Site == nil {
		return nil
	}
	return &c.Site.ID
}

// ReplaceAnswers deletes a check-in's answers and writes answers instead.
func (r Repo) ReplaceAnswers(ctx context.Context, checkinID uuid.UUID, answers []Answer) error {
	if _, err := r.q.Exec(ctx, `DELETE FROM checkin_answers WHERE checkin_id = $1`, checkinID); err != nil {
		return err
	}
	for _, a := range answers {
		snap, err := json.Marshal(a.Item)
		if err != nil {
			return err
		}
		if _, err := r.q.Exec(ctx, `
			INSERT INTO checkin_answers (checkin_id, item_id, item_snapshot, value) VALUES ($1, $2, $3, $4)`,
			checkinID, a.ItemID, snap, []byte(a.Value)); err != nil {
			return err
		}
	}
	return nil
}

func (r Repo) InsertRevision(ctx context.Context, checkinID uuid.UUID, revision int, reason string,
	snapshot *Checkin, editedBy uuid.UUID) error {
	b, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	_, err = r.q.Exec(ctx, `
		INSERT INTO checkin_revisions (checkin_id, revision, reason, snapshot, edited_by, client_updated_at)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		checkinID, revision, reason, b, editedBy, snapshot.ClientUpdatedAt)
	return err
}

// ListRevisions returns a check-in's earlier versions, newest first.
func (r Repo) ListRevisions(ctx context.Context, checkinID uuid.UUID) ([]Revision, error) {
	rows, err := r.q.Query(ctx, `
		SELECT revision, reason, client_updated_at, created_at, snapshot
		FROM checkin_revisions WHERE checkin_id = $1 ORDER BY id DESC`, checkinID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	revs := []Revision{}
	for rows.Next() {
		var (
			rv   Revision
			snap []byte
		)
		if err := rows.Scan(&rv.Revision, &rv.Reason, &rv.ClientUpdatedAt, &rv.CreatedAt, &snap); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(snap, &rv.Snapshot); err != nil {
			return nil, fmt.Errorf("revision snapshot: %w", err)
		}
		rv.ClientUpdatedAt, rv.CreatedAt = rv.ClientUpdatedAt.UTC(), rv.CreatedAt.UTC()
		revs = append(revs, rv)
	}
	return revs, rows.Err()
}

// Cursor is a position in a user's check-ins ordered by (updated_at, id).
type Cursor struct {
	UpdatedAt time.Time
	ID        uuid.UUID
}

// ListChanged returns up to limit of a user's check-ins changed after since
// (exclusive) and after cursor, in (updated_at, id) order, without answers.
func (r Repo) ListChanged(ctx context.Context, userID uuid.UUID, since *time.Time, after *Cursor, limit int) ([]Checkin, error) {
	where := []string{`user_id = $1`}
	args := []any{userID}
	if since != nil {
		args = append(args, *since)
		where = append(where, fmt.Sprintf(`updated_at > $%d`, len(args)))
	}
	if after != nil {
		args = append(args, after.UpdatedAt, after.ID)
		where = append(where, fmt.Sprintf(`(updated_at, id) > ($%d, $%d)`, len(args)-1, len(args)))
	}
	args = append(args, limit)
	rows, err := r.q.Query(ctx, fmt.Sprintf(`SELECT %s FROM checkins WHERE %s ORDER BY updated_at, id LIMIT $%d`,
		checkinColumns, strings.Join(where, " AND "), len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cs := []Checkin{}
	for rows.Next() {
		c, err := scanCheckin(rows)
		if err != nil {
			return nil, err
		}
		cs = append(cs, *c)
	}
	return cs, rows.Err()
}
