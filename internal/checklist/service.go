package checklist

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/yourorg/checkin-api/internal/apperr"
	"github.com/yourorg/checkin-api/internal/audit"
	"github.com/yourorg/checkin-api/internal/db"
	"github.com/yourorg/checkin-api/internal/user"
)

type Service struct {
	pool  *pgxpool.Pool
	repo  Repo
	users user.Repo
}

func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool, repo: NewRepo(pool), users: user.NewRepo(pool)}
}

// ItemInput describes a new item.
type ItemInput struct {
	Label      string          `json:"label"`
	ItemType   string          `json:"item_type" enums:"checkbox,text,number,select,photo"`
	Options    json.RawMessage `json:"options" swaggertype:"object"`
	IsRequired bool            `json:"is_required"`
	SortOrder  *int            `json:"sort_order"` // default: after the last item
}

type CreateTemplateInput struct {
	Role        string      `json:"role"` // role code
	Name        string      `json:"name"`
	Description string      `json:"description"`
	IsActive    *bool       `json:"is_active"` // default true
	Geofence    bool        `json:"geofence"`  // check-ins expected at a site
	Items       []ItemInput `json:"items"`
}

type UpdateTemplateInput struct {
	Role        *string `json:"role"`
	Name        *string `json:"name"`
	Description *string `json:"description"`
	IsActive    *bool   `json:"is_active"`
	Geofence    *bool   `json:"geofence"`
}

// UpdateItemInput changes an item. item_type can't be changed; sending it is
// accepted only when it matches the item's current type.
type UpdateItemInput struct {
	Label      *string         `json:"label"`
	ItemType   *string         `json:"item_type"`
	Options    json.RawMessage `json:"options" swaggertype:"object"`
	IsRequired *bool           `json:"is_required"`
	SortOrder  *int            `json:"sort_order"`
}

// --- reads ---

func (s *Service) Get(ctx context.Context, id uuid.UUID, includeArchived bool) (*Template, error) {
	return s.get(ctx, s.repo, id, includeArchived)
}

func (s *Service) get(ctx context.Context, repo Repo, id uuid.UUID, includeArchived bool) (*Template, error) {
	t, err := repo.GetTemplate(ctx, id)
	if db.IsNotFound(err) {
		return nil, apperr.ErrNotFound
	} else if err != nil {
		return nil, err
	}
	ts := []Template{*t}
	if err := repo.AttachItems(ctx, ts, includeArchived); err != nil {
		return nil, err
	}
	return &ts[0], nil
}

func (s *Service) List(ctx context.Context, f ListFilter, includeArchived bool) ([]Template, error) {
	ts, err := s.repo.ListTemplates(ctx, f)
	if err != nil {
		return nil, err
	}
	return ts, s.repo.AttachItems(ctx, ts, includeArchived)
}

// ForRole returns the active templates of a role with their current items:
// what a user with that role fills in.
func (s *Service) ForRole(ctx context.Context, roleID uuid.UUID) ([]Template, error) {
	active := true
	return s.List(ctx, ListFilter{RoleID: &roleID, Active: &active}, false)
}

// --- templates ---

func (s *Service) CreateTemplate(ctx context.Context, actor *user.User, in CreateTemplateInput) (*Template, error) {
	errs := map[string]string{}
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > maxNameLen {
		errs["name"] = fmt.Sprintf("is required (max %d characters)", maxNameLen)
	}
	if len(in.Description) > maxDescriptionLen {
		errs["description"] = fmt.Sprintf("max %d characters", maxDescriptionLen)
	}
	if strings.TrimSpace(in.Role) == "" {
		errs["role"] = "is required"
	}
	if len(in.Items) > maxItemsPerCreate {
		errs["items"] = fmt.Sprintf("at most %d items", maxItemsPerCreate)
	}
	items := make([]Item, 0, len(in.Items))
	for i, ii := range in.Items {
		it, itemErrs := newItem(ii)
		for k, v := range itemErrs {
			errs[fmt.Sprintf("items[%d].%s", i, k)] = v
		}
		if it.SortOrder < 0 { // not given: keep the order sent
			it.SortOrder = i
		}
		items = append(items, it)
	}
	if len(errs) > 0 {
		return nil, apperr.ErrValidation.WithDetails(errs)
	}
	isActive := in.IsActive == nil || *in.IsActive

	id := uuid.Must(uuid.NewV7())
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		repo := s.repo.WithQ(tx)
		roleID, err := s.roleID(ctx, tx, in.Role)
		if err != nil {
			return err
		}
		if err := repo.CreateTemplate(ctx, id, roleID, name, in.Description, isActive, in.Geofence, &actor.ID); err != nil {
			return err
		}
		for _, it := range items {
			if err := repo.CreateItem(ctx, id, it); err != nil {
				return err
			}
		}
		return audit.Log(ctx, tx, &actor.ID, "checklist_template.create", "checklist_template", id.String(), in)
	})
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, id, false)
}

// UpdateTemplate changes the fields sent. The version goes up only when
// something actually changes.
func (s *Service) UpdateTemplate(ctx context.Context, actor *user.User, id uuid.UUID, in UpdateTemplateInput) (*Template, error) {
	errs := map[string]string{}
	if in.Name != nil {
		n := strings.TrimSpace(*in.Name)
		if n == "" || len(n) > maxNameLen {
			errs["name"] = fmt.Sprintf("is required (max %d characters)", maxNameLen)
		}
		in.Name = &n
	}
	if in.Description != nil && len(*in.Description) > maxDescriptionLen {
		errs["description"] = fmt.Sprintf("max %d characters", maxDescriptionLen)
	}
	if len(errs) > 0 {
		return nil, apperr.ErrValidation.WithDetails(errs)
	}

	var out *Template
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		repo := s.repo.WithQ(tx)
		cur, err := repo.LockTemplate(ctx, id)
		if db.IsNotFound(err) {
			return apperr.ErrNotFound
		} else if err != nil {
			return err
		}
		var f TemplateFields
		changed := false
		if in.Role != nil && *in.Role != cur.Role.Code {
			roleID, err := s.roleID(ctx, tx, *in.Role)
			if err != nil {
				return err
			}
			f.RoleID, changed = &roleID, true
		}
		if in.Name != nil && *in.Name != cur.Name {
			f.Name, changed = in.Name, true
		}
		if in.Description != nil && *in.Description != cur.Description {
			f.Description, changed = in.Description, true
		}
		if in.IsActive != nil && *in.IsActive != cur.IsActive {
			f.IsActive, changed = in.IsActive, true
		}
		if in.Geofence != nil && *in.Geofence != cur.Geofence {
			f.Geofence, changed = in.Geofence, true
		}
		if changed {
			if err := repo.UpdateTemplate(ctx, id, f); err != nil {
				return err
			}
			if err := audit.Log(ctx, tx, &actor.ID, "checklist_template.update", "checklist_template", id.String(), in); err != nil {
				return err
			}
		}
		out, err = s.get(ctx, repo, id, false)
		return err
	})
	return out, err
}

// --- items ---

// AddItem appends an item to a template and returns the template.
func (s *Service) AddItem(ctx context.Context, actor *user.User, templateID uuid.UUID, in ItemInput) (*Template, error) {
	it, errs := newItem(in)
	if len(errs) > 0 {
		return nil, apperr.ErrValidation.WithDetails(errs)
	}
	var out *Template
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		repo := s.repo.WithQ(tx)
		if _, err := repo.LockTemplate(ctx, templateID); db.IsNotFound(err) {
			return apperr.ErrNotFound
		} else if err != nil {
			return err
		}
		if it.SortOrder < 0 {
			n, err := repo.NextSortOrder(ctx, templateID)
			if err != nil {
				return err
			}
			it.SortOrder = n
		}
		if err := repo.CreateItem(ctx, templateID, it); err != nil {
			return err
		}
		if err := repo.BumpVersion(ctx, templateID); err != nil {
			return err
		}
		if err := audit.Log(ctx, tx, &actor.ID, "checklist_item.create", "checklist_item", it.ID.String(),
			map[string]any{"template_id": templateID, "input": in}); err != nil {
			return err
		}
		var err error
		out, err = s.get(ctx, repo, templateID, false)
		return err
	})
	return out, err
}

// UpdateItem changes an item's label, options, required flag or position.
// The version goes up only when something actually changes.
func (s *Service) UpdateItem(ctx context.Context, actor *user.User, templateID, itemID uuid.UUID, in UpdateItemInput) (*Template, error) {
	var out *Template
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		repo := s.repo.WithQ(tx)
		if _, err := repo.LockTemplate(ctx, templateID); db.IsNotFound(err) {
			return apperr.ErrNotFound
		} else if err != nil {
			return err
		}
		cur, err := repo.GetItem(ctx, templateID, itemID)
		if db.IsNotFound(err) || (err == nil && cur.ArchivedAt != nil) {
			return apperr.ErrNotFound
		} else if err != nil {
			return err
		}
		next, errs := applyItemUpdate(*cur, in)
		if len(errs) > 0 {
			return apperr.ErrValidation.WithDetails(errs)
		}
		if !sameItem(*cur, next) {
			if err := repo.UpdateItem(ctx, next); err != nil {
				return err
			}
			if err := repo.BumpVersion(ctx, templateID); err != nil {
				return err
			}
			if err := audit.Log(ctx, tx, &actor.ID, "checklist_item.update", "checklist_item", itemID.String(),
				map[string]any{"template_id": templateID, "input": in}); err != nil {
				return err
			}
		}
		out, err = s.get(ctx, repo, templateID, false)
		return err
	})
	return out, err
}

// ArchiveItem removes an item from the template going forward. Past check-ins
// keep their answers to it.
func (s *Service) ArchiveItem(ctx context.Context, actor *user.User, templateID, itemID uuid.UUID) (*Template, error) {
	var out *Template
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		repo := s.repo.WithQ(tx)
		if _, err := repo.LockTemplate(ctx, templateID); db.IsNotFound(err) {
			return apperr.ErrNotFound
		} else if err != nil {
			return err
		}
		cur, err := repo.GetItem(ctx, templateID, itemID)
		if db.IsNotFound(err) || (err == nil && cur.ArchivedAt != nil) {
			return apperr.ErrNotFound
		} else if err != nil {
			return err
		}
		if err := repo.ArchiveItem(ctx, itemID); err != nil {
			return err
		}
		if err := repo.BumpVersion(ctx, templateID); err != nil {
			return err
		}
		if err := audit.Log(ctx, tx, &actor.ID, "checklist_item.archive", "checklist_item", itemID.String(),
			map[string]any{"template_id": templateID}); err != nil {
			return err
		}
		out, err = s.get(ctx, repo, templateID, false)
		return err
	})
	return out, err
}

// --- helpers ---

func (s *Service) roleID(ctx context.Context, q db.Querier, code string) (uuid.UUID, error) {
	role, err := s.users.WithQ(q).GetRoleByCode(ctx, strings.TrimSpace(code))
	if db.IsNotFound(err) {
		return uuid.Nil, apperr.ErrValidation.WithDetails(map[string]string{"role": "unknown role"})
	} else if err != nil {
		return uuid.Nil, err
	}
	return role.ID, nil
}

// newItem validates a new item. SortOrder is -1 when the input didn't set it.
func newItem(in ItemInput) (Item, map[string]string) {
	errs := map[string]string{}
	it := Item{
		ID:         uuid.Must(uuid.NewV7()),
		Label:      strings.TrimSpace(in.Label),
		ItemType:   in.ItemType,
		IsRequired: in.IsRequired,
		SortOrder:  -1,
	}
	if it.Label == "" || len(it.Label) > maxLabelLen {
		errs["label"] = fmt.Sprintf("is required (max %d characters)", maxLabelLen)
	}
	if in.SortOrder != nil {
		if *in.SortOrder < 0 {
			errs["sort_order"] = "must be 0 or more"
		}
		it.SortOrder = *in.SortOrder
	}
	if !validItemType(in.ItemType) {
		errs["item_type"] = "must be one of checkbox, text, number, select, photo"
		return it, errs
	}
	opts, err := parseOptions(in.Options)
	if err != nil {
		errs["options"] = err.Error()
	} else if msg := validateOptions(in.ItemType, &opts); msg != "" {
		errs["options"] = msg
	}
	it.Options = opts
	return it, errs
}

// applyItemUpdate returns cur with in applied.
func applyItemUpdate(cur Item, in UpdateItemInput) (Item, map[string]string) {
	errs := map[string]string{}
	next := cur
	if in.ItemType != nil && *in.ItemType != cur.ItemType {
		errs["item_type"] = "can't be changed; archive this item and add a new one"
	}
	if in.Label != nil {
		next.Label = strings.TrimSpace(*in.Label)
		if next.Label == "" || len(next.Label) > maxLabelLen {
			errs["label"] = fmt.Sprintf("is required (max %d characters)", maxLabelLen)
		}
	}
	if in.IsRequired != nil {
		next.IsRequired = *in.IsRequired
	}
	if in.SortOrder != nil {
		if *in.SortOrder < 0 {
			errs["sort_order"] = "must be 0 or more"
		}
		next.SortOrder = *in.SortOrder
	}
	if len(in.Options) > 0 { // absent: unchanged; null or {}: cleared
		opts, err := parseOptions(in.Options)
		if err != nil {
			errs["options"] = err.Error()
		} else if msg := validateOptions(cur.ItemType, &opts); msg != "" {
			errs["options"] = msg
		}
		next.Options = opts
	}
	return next, errs
}

func sameItem(a, b Item) bool {
	if a.Label != b.Label || a.IsRequired != b.IsRequired || a.SortOrder != b.SortOrder {
		return false
	}
	ja, _ := json.Marshal(a.Options)
	jb, _ := json.Marshal(b.Options)
	return string(ja) == string(jb)
}
