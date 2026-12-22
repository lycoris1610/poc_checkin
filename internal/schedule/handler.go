package schedule

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/yourorg/checkin-api/internal/apperr"
	"github.com/yourorg/checkin-api/internal/csvout"
	"github.com/yourorg/checkin-api/internal/user"
)

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

type scheduleResponse struct {
	Data Schedule `json:"data"`
}

type schedulesResponse struct {
	Data []Schedule `json:"data"`
}

type dayResponse struct {
	Data []Due `json:"data"`
}

type completionResponse struct {
	Data Completion `json:"data"`
}

type missedResponse struct {
	Data []MissedRow `json:"data"`
}

func (h *Handler) RegisterMe(g *gin.RouterGroup) {
	g.GET("/me/schedule", h.myDay)
}

// RegisterAdmin mounts admin routes on a group already restricted to system_admin.
func (h *Handler) RegisterAdmin(g *gin.RouterGroup) {
	g.GET("/schedules", h.list)
	g.POST("/schedules", h.create)
	g.GET("/schedules/:id", h.get)
	g.PATCH("/schedules/:id", h.update)
	g.GET("/reports/completion", h.completion)
	g.GET("/reports/missed", h.missed)
}

// myDay godoc
//
//	@Summary		What is due today
//	@Description	The current user's scheduled check-ins for a date in their time zone, by due time. A check-in of the template made between opens_at and due_at is done; until closes_at it is late; after that the day is missed. Pending statuses: upcoming (not open yet), open, overdue (past due_at, before closes_at).
//	@Tags			me
//	@Produce		json
//	@Security		BearerAuth
//	@Param			date	query		string	false	"Local date YYYY-MM-DD (default today)"
//	@Success		200		{object}	dayResponse
//	@Failure		401		{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		422		{object}	apperr.Response	"VALIDATION_FAILED"
//	@Router			/me/schedule [get]
func (h *Handler) myDay(c *gin.Context) {
	out, err := h.svc.MyDay(c.Request.Context(), user.Current(c), c.Query("date"))
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, dayResponse{Data: out})
}

// list godoc
//
//	@Summary	List schedules
//	@Tags		admin
//	@Produce	json
//	@Security	BearerAuth
//	@Param		template_id	query		string	false	"Template ID"
//	@Param		role		query		string	false	"Role code"
//	@Success	200			{object}	schedulesResponse
//	@Failure	401			{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure	403			{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure	422			{object}	apperr.Response	"VALIDATION_FAILED"
//	@Router		/admin/schedules [get]
func (h *Handler) list(c *gin.Context) {
	f := Filter{RoleCode: c.Query("role")}
	var ok bool
	if f.TemplateID, ok = queryUUID(c, "template_id"); !ok {
		return
	}
	out, err := h.svc.List(c.Request.Context(), f)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, schedulesResponse{Data: out})
}

// create godoc
//
//	@Summary		Create a schedule
//	@Description	Makes a template due for every active user of its role. Times are each user's local time. Defaults: every day, opens_at 00:00, remind_before_minutes 30 (0 = no reminder), grace_minutes 60, notify_missed true. Reminders and missed-check-in notifications are sent once per user and day.
//	@Tags			admin
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		Input	true	"Schedule (template_id and due_at required)"
//	@Success		201		{object}	scheduleResponse
//	@Failure		400		{object}	apperr.Response	"BAD_REQUEST"
//	@Failure		401		{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403		{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure		422		{object}	apperr.Response	"VALIDATION_FAILED"
//	@Router			/admin/schedules [post]
func (h *Handler) create(c *gin.Context) {
	var in Input
	if err := c.ShouldBindJSON(&in); err != nil {
		apperr.Respond(c, apperr.ErrBadRequest)
		return
	}
	out, err := h.svc.Create(c.Request.Context(), user.Current(c), in)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusCreated, scheduleResponse{Data: *out})
}

// get godoc
//
//	@Summary	Get a schedule
//	@Tags		admin
//	@Produce	json
//	@Security	BearerAuth
//	@Param		id	path		string	true	"Schedule ID (UUID)"
//	@Success	200	{object}	scheduleResponse
//	@Failure	401	{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure	403	{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure	404	{object}	apperr.Response	"NOT_FOUND"
//	@Router		/admin/schedules/{id} [get]
func (h *Handler) get(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		apperr.Respond(c, apperr.ErrNotFound)
		return
	}
	out, err := h.svc.Get(c.Request.Context(), id)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, scheduleResponse{Data: *out})
}

// update godoc
//
//	@Summary		Update a schedule
//	@Description	Only the fields sent are changed; template_id can't be. Set is_active to false to stop a schedule (it then leaves reports too).
//	@Tags			admin
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string	true	"Schedule ID (UUID)"
//	@Param			body	body		Input	true	"Fields to change"
//	@Success		200		{object}	scheduleResponse
//	@Failure		400		{object}	apperr.Response	"BAD_REQUEST"
//	@Failure		401		{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403		{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure		404		{object}	apperr.Response	"NOT_FOUND"
//	@Failure		422		{object}	apperr.Response	"VALIDATION_FAILED"
//	@Router			/admin/schedules/{id} [patch]
func (h *Handler) update(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		apperr.Respond(c, apperr.ErrNotFound)
		return
	}
	var in Input
	if err := c.ShouldBindJSON(&in); err != nil {
		apperr.Respond(c, apperr.ErrBadRequest)
		return
	}
	out, err := h.svc.Update(c.Request.Context(), user.Current(c), id, in)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, scheduleResponse{Data: *out})
}

func reportFilter(c *gin.Context) (ReportFilter, bool) {
	f := ReportFilter{From: c.Query("from"), To: c.Query("to"), RoleCode: c.Query("role")}
	var ok bool
	if f.TemplateID, ok = queryUUID(c, "template_id"); !ok {
		return f, false
	}
	if f.UserID, ok = queryUUID(c, "user_id"); !ok {
		return f, false
	}
	return f, true
}

// completion godoc
//
//	@Summary		Completion report
//	@Description	For each local date and running schedule: how many active users of its role were done on time, late, missed, or are still pending. Uses the schedules and users as they are now. format=csv downloads it.
//	@Tags			admin
//	@Produce		json
//	@Produce		text/csv
//	@Security		BearerAuth
//	@Param			from		query		string	true	"First local date YYYY-MM-DD"
//	@Param			to			query		string	true	"Last local date YYYY-MM-DD (at most 92 days)"
//	@Param			role		query		string	false	"Role code"
//	@Param			template_id	query		string	false	"Template ID"
//	@Param			user_id		query		string	false	"Only this user"
//	@Param			format		query		string	false	"csv to download"
//	@Success		200			{object}	completionResponse
//	@Failure		401			{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403			{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure		422			{object}	apperr.Response	"VALIDATION_FAILED"
//	@Router			/admin/reports/completion [get]
func (h *Handler) completion(c *gin.Context) {
	f, ok := reportFilter(c)
	if !ok {
		return
	}
	out, err := h.svc.Completion(c.Request.Context(), f)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	if !csvout.Wanted(c) {
		c.JSON(http.StatusOK, completionResponse{Data: *out})
		return
	}
	csvout.Write(c, fmt.Sprintf("completion_%s_%s.csv", f.From, f.To),
		[]string{"date", "role", "template", "due_at", "expected", "done", "late", "missed", "pending", "completion_rate", "schedule_id", "template_id"},
		func(write func([]string) error) error {
			for _, r := range out.Rows {
				if err := write([]string{r.Date, r.Role.Code, r.Template.Name, r.DueAt,
					strconv.Itoa(r.Expected), strconv.Itoa(r.Done), strconv.Itoa(r.Late), strconv.Itoa(r.Missed),
					strconv.Itoa(r.Pending), rate(r.CompletionRate), r.ScheduleID.String(), r.Template.ID.String()}); err != nil {
					return err
				}
			}
			return nil
		})
}

// missed godoc
//
//	@Summary		Missed check-ins
//	@Description	Every scheduled check-in an active user missed between two local dates. format=csv downloads it.
//	@Tags			admin
//	@Produce		json
//	@Produce		text/csv
//	@Security		BearerAuth
//	@Param			from		query		string	true	"First local date YYYY-MM-DD"
//	@Param			to			query		string	true	"Last local date YYYY-MM-DD (at most 92 days)"
//	@Param			role		query		string	false	"Role code"
//	@Param			template_id	query		string	false	"Template ID"
//	@Param			user_id		query		string	false	"Only this user"
//	@Param			format		query		string	false	"csv to download"
//	@Success		200			{object}	missedResponse
//	@Failure		401			{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403			{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure		422			{object}	apperr.Response	"VALIDATION_FAILED"
//	@Router			/admin/reports/missed [get]
func (h *Handler) missed(c *gin.Context) {
	f, ok := reportFilter(c)
	if !ok {
		return
	}
	out, err := h.svc.Missed(c.Request.Context(), f)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	if !csvout.Wanted(c) {
		c.JSON(http.StatusOK, missedResponse{Data: out})
		return
	}
	csvout.Write(c, fmt.Sprintf("missed_%s_%s.csv", f.From, f.To),
		[]string{"date", "role", "template", "user_email", "user_name", "due_at", "schedule_id", "user_id"},
		func(write func([]string) error) error {
			for _, r := range out {
				if err := write([]string{r.Date, r.Role.Code, r.Template.Name, r.User.Email, r.User.Name,
					r.DueAt.Format(time.RFC3339), r.ScheduleID.String(), r.User.ID.String()}); err != nil {
					return err
				}
			}
			return nil
		})
}

func rate(r *float64) string {
	if r == nil {
		return ""
	}
	return strconv.FormatFloat(*r, 'f', 4, 64)
}

// queryUUID reads an optional UUID query parameter; an invalid one is a
// validation error (already sent).
func queryUUID(c *gin.Context, name string) (*uuid.UUID, bool) {
	v := c.Query(name)
	if v == "" {
		return nil, true
	}
	id, err := uuid.Parse(v)
	if err != nil {
		apperr.Respond(c, apperr.ErrValidation.WithDetails(map[string]string{name: "must be a UUID"}))
		return nil, false
	}
	return &id, true
}
