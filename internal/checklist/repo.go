package checklist

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/yourorg/checkin-api/internal/db"
)

// Repo is the Postgres access layer for checklist templates and items.
type Repo struct{ q db.Querier }

func NewRepo(q db.Querier) Repo { return Repo{q: q} }

// WithQ returns a Repo bound to q (typically a transaction).
func (r Repo) WithQ(q db.Querier) Repo { return Repo{q: q} }

const templateSelect = `
SELECT t.id, t.name, t.description, t.version, t.is_active, t.geofence, t.created_at, t.updated_at,
       r.id, r.code, r.name
FROM checklist_templates t JOIN roles r ON r.id = t.role_id`

func scanTemplate(row pgx.Row) (*Template, error) {
	var t Template
	err := row.Scan(&t.ID, &t.Name, &t.Description, &t.Version, &t.IsActive, &t.Geofence, &t.CreatedAt, &t.UpdatedAt,
		&t.Role.ID, &t.Role.Code, &t.Role.Name)
	if err != nil {
		return nil, err
	}
	t.Items = []Item{}
	return &t, nil
}

func (r Repo) GetTemplate(ctx context.Context, id uuid.UUID) (*Template, error) {
	return scanTemplate(r.q.QueryRow(ctx, templateSelect+` WHERE t.id = $1`, id))
}

// LockTemplate reads a template and locks its row until the transaction ends,
// so concurrent edits bump the version one at a time.
func (r Repo) LockTemplate(ctx context.Context, id uuid.UUID) (*Template, error) {
	return scanTemplate(r.q.QueryRow(ctx, templateSelect+` WHERE t.id = $1 FOR UPDATE OF t`, id))
}

type ListFilter struct {
	RoleCode string
	RoleID   *uuid.UUID
	Active   *bool
}

func (r Repo) ListTemplates(ctx context.Context, f ListFilter) ([]Template, error) {
	var (
		where []string
		args  []any
	)
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	if f.RoleCode != "" {
		add(`r.code = $%d`, f.RoleCode)
	}
	if f.RoleID != nil {
		add(`t.role_id = $%d`, *f.RoleID)
	}
	if f.Active != nil {
		add(`t.is_active = $%d`, *f.Active)
	}
	cond := ""
	if len(where) > 0 {
		cond = " WHERE " + strings.Join(where, " AND ")
	}
	rows, err := r.q.Query(ctx, templateSelect+cond+` ORDER BY r.code, t.name, t.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	templates := []Template{}
	for rows.Next() {
		t, err := scanTemplate(rows)
		if err != nil {
			return nil, err
		}
		templates = append(templates, *t)
	}
	return templates, rows.Err()
}

// AttachItems loads the items of every template in ts, in display order.
// Archived items are included only when includeArchived is true.
func (r Repo) AttachItems(ctx context.Context, ts []Template, includeArchived bool) error {
	if len(ts) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, len(ts))
	index := make(map[uuid.UUID]int, len(ts))
	for i := range ts {
		ids[i] = ts[i].ID
		index[ts[i].ID] = i
	}
	q := itemSelect + ` WHERE template_id = ANY($1)`
	if !includeArchived {
		q += ` AND archived_at IS NULL`
	}
	rows, err := r.q.Query(ctx, q+` ORDER BY sort_order, created_at, id`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var templateID uuid.UUID
		it, err := scanItem(rows, &templateID)
		if err != nil {
			return err
		}
		i := index[templateID]
		ts[i].Items = append(ts[i].Items, *it)
	}
	return rows.Err()
}

func (r Repo) CreateTemplate(ctx context.Context, id, roleID uuid.UUID, name, description string, isActive, geofence bool, createdBy *uuid.UUID) error {
	_, err := r.q.Exec(ctx, `
		INSERT INTO checklist_templates (id, role_id, name, description, is_active, geofence, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		id, roleID, name, description, isActive, geofence, createdBy)
	return err
}

type TemplateFields struct {
	RoleID      *uuid.UUID
	Name        *string
	Description *string
	IsActive    *bool
	Geofence    *bool
}

// UpdateTemplate applies the set fields and increments the version.
func (r Repo) UpdateTemplate(ctx context.Context, id uuid.UUID, f TemplateFields) error {
	_, err := r.q.Exec(ctx, `
		UPDATE checklist_templates SET
			role_id     = COALESCE($2, role_id),
			name        = COALESCE($3, name),
			description = COALESCE($4, description),
			is_active   = COALESCE($5, is_active),
			geofence    = COALESCE($6, geofence),
			version     = version + 1
		WHERE id = $1`,
		id, f.RoleID, f.Name, f.Description, f.IsActive, f.Geofence)
	return err
}

// BumpVersion increments a template's version after one of its items changed.
func (r Repo) BumpVersion(ctx context.Context, id uuid.UUID) error {
	_, err := r.q.Exec(ctx, `UPDATE checklist_templates SET version = version + 1 WHERE id = $1`, id)
	return err
}

// --- items ---

const itemSelect = `
SELECT id, template_id, label, item_type, options, is_required, sort_order, archived_at, created_at, updated_at
FROM checklist_items`

func scanItem(row pgx.Row, templateID *uuid.UUID) (*Item, error) {
	var (
		it   Item
		opts []byte
	)
	err := row.Scan(&it.ID, templateID, &it.Label, &it.ItemType, &opts, &it.IsRequired, &it.SortOrder,
		&it.ArchivedAt, &it.CreatedAt, &it.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(opts, &it.Options); err != nil {
		return nil, fmt.Errorf("item %s options: %w", it.ID, err)
	}
	return &it, nil
}

// GetItem returns an item of the given template, archived or not.
func (r Repo) GetItem(ctx context.Context, templateID, itemID uuid.UUID) (*Item, error) {
	var tid uuid.UUID
	return scanItem(r.q.QueryRow(ctx, itemSelect+` WHERE id = $1 AND template_id = $2`, itemID, templateID), &tid)
}

// NextSortOrder is one more than the largest sort_order in the template.
func (r Repo) NextSortOrder(ctx context.Context, templateID uuid.UUID) (int, error) {
	var n int
	err := r.q.QueryRow(ctx,
		`SELECT COALESCE(max(sort_order), -1) + 1 FROM checklist_items WHERE template_id = $1`,
		templateID).Scan(&n)
	return n, err
}

func (r Repo) CreateItem(ctx context.Context, templateID uuid.UUID, it Item) error {
	opts, err := json.Marshal(it.Options)
	if err != nil {
		return err
	}
	_, err = r.q.Exec(ctx, `
		INSERT INTO checklist_items (id, template_id, label, item_type, options, is_required, sort_order)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		it.ID, templateID, it.Label, it.ItemType, opts, it.IsRequired, it.SortOrder)
	return err
}

// UpdateItem writes label, options, is_required and sort_order as given.
func (r Repo) UpdateItem(ctx context.Context, it Item) error {
	opts, err := json.Marshal(it.Options)
	if err != nil {
		return err
	}
	_, err = r.q.Exec(ctx, `
		UPDATE checklist_items SET label = $2, options = $3, is_required = $4, sort_order = $5
		WHERE id = $1`,
		it.ID, it.Label, opts, it.IsRequired, it.SortOrder)
	return err
}

func (r Repo) ArchiveItem(ctx context.Context, itemID uuid.UUID) error {
	_, err := r.q.Exec(ctx, `UPDATE checklist_items SET archived_at = now() WHERE id = $1`, itemID)
	return err
}
