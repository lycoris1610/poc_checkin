package checkin

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const attachmentColumns = `id, checkin_id, item_id, storage_key, content_type, size_bytes, sha256,
	width, height, taken_at, lat, lng, created_at`

func scanAttachment(row pgx.Row) (*Attachment, error) {
	var a Attachment
	err := row.Scan(&a.ID, &a.checkinID, &a.ItemID, &a.storageKey, &a.ContentType, &a.SizeBytes, &a.SHA256,
		&a.Width, &a.Height, &a.TakenAt, &a.Lat, &a.Lng, &a.CreatedAt)
	if err != nil {
		return nil, err
	}
	a.TakenAt, a.CreatedAt = a.TakenAt.UTC(), a.CreatedAt.UTC()
	a.URL = "/api/v1/attachments/" + a.ID.String()
	return &a, nil
}

func (r Repo) GetAttachment(ctx context.Context, id uuid.UUID) (*Attachment, error) {
	return scanAttachment(r.q.QueryRow(ctx, `SELECT `+attachmentColumns+` FROM attachments WHERE id = $1`, id))
}

func (r Repo) InsertAttachment(ctx context.Context, a *Attachment) error {
	_, err := r.q.Exec(ctx, `
		INSERT INTO attachments (id, checkin_id, item_id, storage_key, content_type, size_bytes, sha256,
			width, height, taken_at, lat, lng)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		a.ID, a.checkinID, a.ItemID, a.storageKey, a.ContentType, a.SizeBytes, a.SHA256,
		a.Width, a.Height, a.TakenAt, a.Lat, a.Lng)
	return err
}

// CountAttachments returns how many photos a check-in has per item.
func (r Repo) CountAttachments(ctx context.Context, checkinID uuid.UUID) (map[uuid.UUID]int, error) {
	rows, err := r.q.Query(ctx, `SELECT item_id, count(*) FROM attachments WHERE checkin_id = $1 GROUP BY item_id`, checkinID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[uuid.UUID]int{}
	for rows.Next() {
		var (
			id uuid.UUID
			n  int
		)
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		counts[id] = n
	}
	return counts, rows.Err()
}

// SetMediaComplete stores the flag. It always touches updated_at, so delta
// sync reports the check-in after a photo is added.
func (r Repo) SetMediaComplete(ctx context.Context, checkinID uuid.UUID, complete bool) error {
	_, err := r.q.Exec(ctx, `UPDATE checkins SET media_complete = $2 WHERE id = $1`, checkinID, complete)
	return err
}

// AttachAttachments loads the photos of every check-in in cs, oldest first.
func (r Repo) AttachAttachments(ctx context.Context, cs []Checkin) error {
	if len(cs) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, len(cs))
	index := make(map[uuid.UUID]int, len(cs))
	for i := range cs {
		ids[i] = cs[i].ID
		index[cs[i].ID] = i
	}
	rows, err := r.q.Query(ctx, `SELECT `+attachmentColumns+` FROM attachments
		WHERE checkin_id = ANY($1) ORDER BY created_at, id`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		a, err := scanAttachment(rows)
		if err != nil {
			return err
		}
		i := index[a.checkinID]
		cs[i].Attachments = append(cs[i].Attachments, *a)
	}
	return rows.Err()
}
