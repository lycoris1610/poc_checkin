package checkin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/yourorg/checkin-api/internal/apperr"
	"github.com/yourorg/checkin-api/internal/csvout"
	"github.com/yourorg/checkin-api/internal/db"
)

// Admin views of everyone's check-ins: search, CSV export, detail and history.

const (
	maxExportDays = 93
	exportPage    = 500
)

// AdminCheckin is a check-in with who made it and for which template.
type AdminCheckin struct {
	Checkin
	User     UserRef     `json:"user"`
	Template TemplateRef `json:"template"`
}

type UserRef struct {
	ID    uuid.UUID `json:"id"`
	Email string    `json:"email"`
	Name  string    `json:"name"`
	Role  string    `json:"role"` // role code now
}

type TemplateRef struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// AdminFilter narrows the search. From and To bound client_created_at (the
// device time the work was done): From inclusive, To exclusive.
type AdminFilter struct {
	UserID         *uuid.UUID
	RoleCode       string
	TemplateID     *uuid.UUID
	SiteID         *uuid.UUID
	GeofenceStatus string
	MockedOnly     bool
	LateOnly       bool
	From, To       *time.Time
}

// adminCursor is a position in (client_created_at DESC, id DESC) order.
type adminCursor struct {
	At time.Time
	ID uuid.UUID
}

const adminExtra = `,
	(SELECT u.email::text FROM users u WHERE u.id = checkins.user_id),
	(SELECT u.name FROM users u WHERE u.id = checkins.user_id),
	(SELECT r.code FROM users u JOIN roles r ON r.id = u.role_id WHERE u.id = checkins.user_id),
	(SELECT t.name FROM checklist_templates t WHERE t.id = checkins.template_id)`

func (r Repo) AdminList(ctx context.Context, f AdminFilter, after *adminCursor, limit int) ([]AdminCheckin, error) {
	var (
		where []string
		args  []any
	)
	add := func(cond string, v ...any) {
		n := make([]any, len(v))
		for i := range v {
			args = append(args, v[i])
			n[i] = len(args)
		}
		where = append(where, fmt.Sprintf(cond, n...))
	}
	if f.UserID != nil {
		add(`user_id = $%d`, *f.UserID)
	}
	if f.RoleCode != "" {
		add(`user_id IN (SELECT u.id FROM users u JOIN roles r ON r.id = u.role_id WHERE r.code = $%d)`, f.RoleCode)
	}
	if f.TemplateID != nil {
		add(`template_id = $%d`, *f.TemplateID)
	}
	if f.SiteID != nil {
		add(`site_id = $%d`, *f.SiteID)
	}
	if f.GeofenceStatus != "" {
		add(`geofence_status = $%d`, f.GeofenceStatus)
	}
	if f.MockedOnly {
		where = append(where, `is_mocked_location`)
	}
	if f.LateOnly {
		where = append(where, `received_late`)
	}
	if f.From != nil {
		add(`client_created_at >= $%d`, *f.From)
	}
	if f.To != nil {
		add(`client_created_at < $%d`, *f.To)
	}
	if after != nil {
		add(`(client_created_at, id) < ($%d, $%d)`, after.At, after.ID)
	}
	q := `SELECT ` + checkinColumns + adminExtra + ` FROM checkins`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, ` AND `)
	}
	args = append(args, limit)
	rows, err := r.q.Query(ctx, q+fmt.Sprintf(` ORDER BY client_created_at DESC, id DESC LIMIT $%d`, len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AdminCheckin{}
	for rows.Next() {
		var a AdminCheckin
		c, err := scanCheckin(rows, &a.User.Email, &a.User.Name, &a.User.Role, &a.Template.Name)
		if err != nil {
			return nil, err
		}
		a.Checkin = *c
		a.User.ID, a.Template.ID = c.UserID, c.TemplateID
		out = append(out, a)
	}
	return out, rows.Err()
}

// AdminPage is one page of the admin search.
type AdminPage struct {
	Checkins   []AdminCheckin
	NextCursor string
}

func (s *Service) hydrateAdmin(ctx context.Context, as []AdminCheckin) error {
	cs := make([]Checkin, len(as))
	for i := range as {
		cs[i] = as[i].Checkin
	}
	if err := s.hydrate(ctx, s.repo, cs); err != nil {
		return err
	}
	for i := range as {
		as[i].Checkin = cs[i]
	}
	return nil
}

// AdminList searches everyone's check-ins, newest (device time) first.
func (s *Service) AdminList(ctx context.Context, f AdminFilter, cursor string, limit int) (*AdminPage, error) {
	if limit <= 0 || limit > maxLimit {
		limit = defaultLimit
	}
	var after *adminCursor
	if cursor != "" {
		c, err := decodeCursor(cursor)
		if err != nil {
			return nil, apperr.ErrValidation.WithDetails(map[string]string{"cursor": "is invalid"})
		}
		after = &adminCursor{At: c.UpdatedAt, ID: c.ID}
	}
	as, err := s.repo.AdminList(ctx, f, after, limit+1)
	if err != nil {
		return nil, err
	}
	page := &AdminPage{}
	if len(as) > limit {
		as = as[:limit]
		last := as[len(as)-1]
		page.NextCursor = encodeCursor(Cursor{UpdatedAt: last.ClientCreatedAt, ID: last.ID})
	}
	if err := s.hydrateAdmin(ctx, as); err != nil {
		return nil, err
	}
	page.Checkins = as
	return page, nil
}

// AdminExport calls fn for every matching check-in, a page at a time.
func (s *Service) AdminExport(ctx context.Context, f AdminFilter, fn func(AdminCheckin) error) error {
	var after *adminCursor
	for {
		as, err := s.repo.AdminList(ctx, f, after, exportPage)
		if err != nil {
			return err
		}
		if err := s.hydrateAdmin(ctx, as); err != nil {
			return err
		}
		for _, a := range as {
			if err := fn(a); err != nil {
				return err
			}
		}
		if len(as) < exportPage {
			return nil
		}
		last := as[len(as)-1]
		after = &adminCursor{At: last.ClientCreatedAt, ID: last.ID}
	}
}

// AdminGet returns anyone's check-in.
func (s *Service) AdminGet(ctx context.Context, id uuid.UUID) (*Checkin, error) {
	c, err := s.load(ctx, s.repo, id)
	if db.IsNotFound(err) {
		return nil, apperr.ErrNotFound
	}
	return c, err
}

// AdminRevisions returns the history of anyone's check-in.
func (s *Service) AdminRevisions(ctx context.Context, id uuid.UUID) ([]Revision, error) {
	if _, err := s.AdminGet(ctx, id); err != nil {
		return nil, err
	}
	return s.repo.ListRevisions(ctx, id)
}

// --- HTTP ---

type adminListResponse struct {
	Data []AdminCheckin `json:"data"`
	Meta struct {
		NextCursor *string `json:"next_cursor"`
	} `json:"meta"`
}

// RegisterAdmin mounts admin routes on a group already restricted to system_admin.
func (h *Handler) RegisterAdmin(g *gin.RouterGroup) {
	g.GET("/checkins", h.adminList)
	g.GET("/checkins/:id", h.adminGet)
	g.GET("/checkins/:id/revisions", h.adminRevisions)
}

// parseAdminFilter reads the query. from/to are RFC 3339 times, or dates
// (YYYY-MM-DD, UTC) where to includes the whole day.
func parseAdminFilter(c *gin.Context) (AdminFilter, error) {
	var f AdminFilter
	errs := map[string]string{}
	uid := func(name string) *uuid.UUID {
		v := c.Query(name)
		if v == "" {
			return nil
		}
		id, err := uuid.Parse(v)
		if err != nil {
			errs[name] = "must be a UUID"
			return nil
		}
		return &id
	}
	when := func(name string, endOfDay bool) *time.Time {
		v := c.Query(name)
		if v == "" {
			return nil
		}
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return &t
		}
		t, err := time.Parse("2006-01-02", v)
		if err != nil {
			errs[name] = "must be an RFC 3339 time or YYYY-MM-DD"
			return nil
		}
		if endOfDay {
			t = t.AddDate(0, 0, 1)
		}
		return &t
	}
	f.UserID, f.TemplateID, f.SiteID = uid("user_id"), uid("template_id"), uid("site_id")
	f.RoleCode = c.Query("role")
	f.From, f.To = when("from", false), when("to", true)
	switch v := c.Query("geofence_status"); v {
	case "", "not_required", "inside", "outside":
		f.GeofenceStatus = v
	default:
		errs["geofence_status"] = "must be not_required, inside or outside"
	}
	f.MockedOnly, _ = strconv.ParseBool(c.Query("mocked"))
	f.LateOnly, _ = strconv.ParseBool(c.Query("late"))
	if f.From != nil && f.To != nil && !f.To.After(*f.From) {
		errs["to"] = "must be after from"
	}
	if len(errs) > 0 {
		return f, apperr.ErrValidation.WithDetails(errs)
	}
	return f, nil
}

// adminList godoc
//
//	@Summary		Search check-ins
//	@Description	Everyone's check-ins, newest first by device time (client_created_at), with answers and photos. format=csv downloads all matches (from and to required, at most 93 days; answers in one column as "label: value" pairs).
//	@Tags			admin
//	@Produce		json
//	@Produce		text/csv
//	@Security		BearerAuth
//	@Param			user_id			query		string	false	"User ID"
//	@Param			role			query		string	false	"Role code (the user's role now)"
//	@Param			template_id		query		string	false	"Template ID"
//	@Param			site_id			query		string	false	"Site ID"
//	@Param			geofence_status	query		string	false	"not_required, inside or outside"
//	@Param			mocked			query		bool	false	"Only mocked GPS"
//	@Param			late			query		bool	false	"Only received_late"
//	@Param			from			query		string	false	"From (RFC 3339 or YYYY-MM-DD, inclusive)"
//	@Param			to				query		string	false	"To (RFC 3339 exclusive, or YYYY-MM-DD inclusive)"
//	@Param			cursor			query		string	false	"meta.next_cursor of the previous page"
//	@Param			limit			query		int		false	"Page size (default 50, max 200)"
//	@Param			format			query		string	false	"csv to download"
//	@Success		200				{object}	adminListResponse
//	@Failure		401				{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403				{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure		422				{object}	apperr.Response	"VALIDATION_FAILED"
//	@Router			/admin/checkins [get]
func (h *Handler) adminList(c *gin.Context) {
	f, err := parseAdminFilter(c)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	if csvout.Wanted(c) {
		h.adminExport(c, f)
		return
	}
	limit, _ := strconv.Atoi(c.Query("limit"))
	page, err := h.svc.AdminList(c.Request.Context(), f, c.Query("cursor"), limit)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	var res adminListResponse
	res.Data = page.Checkins
	if page.NextCursor != "" {
		res.Meta.NextCursor = &page.NextCursor
	}
	c.JSON(http.StatusOK, res)
}

var exportHeader = []string{
	"id", "client_created_at", "server_received_at", "user_email", "user_name", "role", "template", "template_version",
	"revision", "lat", "lng", "accuracy_m", "is_mocked", "site", "site_distance_m", "geofence_status",
	"received_late", "media_complete", "photos", "note", "answers", "user_id", "template_id",
}

func (h *Handler) adminExport(c *gin.Context, f AdminFilter) {
	if f.From == nil || f.To == nil {
		apperr.Respond(c, apperr.ErrValidation.WithDetails(map[string]string{"from": "from and to are required for CSV"}))
		return
	}
	if f.To.Sub(*f.From) > maxExportDays*24*time.Hour {
		apperr.Respond(c, apperr.ErrValidation.WithDetails(map[string]string{"to": fmt.Sprintf("the range can be at most %d days", maxExportDays)}))
		return
	}
	name := fmt.Sprintf("checkins_%s_%s.csv", f.From.UTC().Format("2006-01-02"), f.To.UTC().Format("2006-01-02"))
	csvout.Write(c, name, exportHeader, func(write func([]string) error) error {
		return h.svc.AdminExport(c.Request.Context(), f, func(a AdminCheckin) error {
			return write(exportRow(a))
		})
	})
}

func exportRow(a AdminCheckin) []string {
	ff := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	site, dist := "", ""
	if a.Site != nil {
		site = a.Site.Name
	}
	if a.SiteDistanceM != nil {
		dist = ff(*a.SiteDistanceM)
	}
	return []string{
		a.ID.String(), a.ClientCreatedAt.Format(time.RFC3339), a.ServerReceivedAt.Format(time.RFC3339),
		a.User.Email, a.User.Name, a.User.Role, a.Template.Name, strconv.Itoa(a.TemplateVersion),
		strconv.Itoa(a.Revision), ff(a.Location.Lat), ff(a.Location.Lng), ff(a.Location.AccuracyM),
		strconv.FormatBool(a.Location.IsMocked), site, dist, a.GeofenceStatus,
		strconv.FormatBool(a.ReceivedLate), strconv.FormatBool(a.MediaComplete), strconv.Itoa(len(a.Attachments)),
		a.Note, answersText(a.Answers), a.UserID.String(), a.TemplateID.String(),
	}
}

// answersText renders answers as "label: value; label: value". Strings are
// unquoted, lists joined with commas.
func answersText(as []Answer) string {
	parts := make([]string, 0, len(as))
	for _, a := range as {
		parts = append(parts, a.Item.Label+": "+valueText(a.Value))
	}
	return strings.Join(parts, "; ")
}

func valueText(raw json.RawMessage) string {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	switch x := v.(type) {
	case string:
		return x
	case []any:
		out := make([]string, len(x))
		for i, e := range x {
			out[i] = fmt.Sprint(e)
		}
		return strings.Join(out, ", ")
	case bool:
		if x {
			return "yes"
		}
		return "no"
	case nil:
		return ""
	default:
		return string(raw)
	}
}

// adminGet godoc
//
//	@Summary	Get any check-in
//	@Tags		admin
//	@Produce	json
//	@Security	BearerAuth
//	@Param		id	path		string	true	"Check-in ID (UUID)"
//	@Success	200	{object}	checkinResponse
//	@Failure	401	{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure	403	{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure	404	{object}	apperr.Response	"NOT_FOUND"
//	@Router		/admin/checkins/{id} [get]
func (h *Handler) adminGet(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		apperr.Respond(c, apperr.ErrNotFound)
		return
	}
	ck, err := h.svc.AdminGet(c.Request.Context(), id)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": ck})
}

// adminRevisions godoc
//
//	@Summary		Edit history of any check-in
//	@Description	Earlier versions, newest first (see GET /checkins/{id}/revisions).
//	@Tags			admin
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string	true	"Check-in ID (UUID)"
//	@Success		200	{object}	revisionListResponse
//	@Failure		401	{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403	{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure		404	{object}	apperr.Response	"NOT_FOUND"
//	@Router			/admin/checkins/{id}/revisions [get]
func (h *Handler) adminRevisions(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		apperr.Respond(c, apperr.ErrNotFound)
		return
	}
	revs, err := h.svc.AdminRevisions(c.Request.Context(), id)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": revs})
}
