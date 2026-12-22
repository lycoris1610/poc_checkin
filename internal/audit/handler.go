package audit

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/yourorg/checkin-api/internal/apperr"
	"github.com/yourorg/checkin-api/internal/db"
)

// Entry is one audit row. actor is null for system actions.
type Entry struct {
	ID        int64           `json:"id"`
	Actor     *Actor          `json:"actor"`
	Action    string          `json:"action"`
	Entity    string          `json:"entity"`
	EntityID  string          `json:"entity_id"`
	Data      json.RawMessage `json:"data" swaggertype:"object"`
	CreatedAt time.Time       `json:"created_at"`
}

type Actor struct {
	ID    uuid.UUID `json:"id"`
	Email string    `json:"email"`
}

type listResponse struct {
	Data []Entry `json:"data"`
	Meta struct {
		NextCursor *string `json:"next_cursor"`
	} `json:"meta"`
}

type Handler struct{ q db.Querier }

func NewHandler(q db.Querier) *Handler { return &Handler{q: q} }

// RegisterAdmin mounts admin routes on a group already restricted to system_admin.
func (h *Handler) RegisterAdmin(g *gin.RouterGroup) {
	g.GET("/audit-logs", h.list)
}

// list godoc
//
//	@Summary		Audit log
//	@Description	Who changed what, newest first. Filters combine.
//	@Tags			admin
//	@Produce		json
//	@Security		BearerAuth
//	@Param			actor_id	query		string	false	"User who acted"
//	@Param			action		query		string	false	"e.g. user.update, notification.send"
//	@Param			entity		query		string	false	"e.g. user, checklist_template, site"
//	@Param			entity_id	query		string	false	"ID of the entity"
//	@Param			cursor		query		string	false	"meta.next_cursor of the previous page"
//	@Param			limit		query		int		false	"Page size (default 50, max 200)"
//	@Success		200			{object}	listResponse
//	@Failure		401			{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403			{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure		422			{object}	apperr.Response	"VALIDATION_FAILED"
//	@Router			/admin/audit-logs [get]
func (h *Handler) list(c *gin.Context) {
	var (
		where []string
		args  []any
	)
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	if v := c.Query("actor_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			apperr.Respond(c, apperr.ErrValidation.WithDetails(map[string]string{"actor_id": "must be a UUID"}))
			return
		}
		add(`a.actor_id = $%d`, id)
	}
	for _, f := range []string{"action", "entity", "entity_id"} {
		if v := c.Query(f); v != "" {
			add(`a.`+f+` = $%d`, v)
		}
	}
	if v := c.Query("cursor"); v != "" {
		before, err := strconv.ParseInt(v, 10, 64)
		if err != nil || before < 1 {
			apperr.Respond(c, apperr.ErrValidation.WithDetails(map[string]string{"cursor": "is invalid"}))
			return
		}
		add(`a.id < $%d`, before)
	}
	limit, _ := strconv.Atoi(c.Query("limit"))
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT a.id, a.actor_id, u.email::text, a.action, a.entity, a.entity_id, a.data, a.created_at
	      FROM audit_logs a LEFT JOIN users u ON u.id = a.actor_id`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, ` AND `)
	}
	args = append(args, limit+1)
	rows, err := h.q.Query(c.Request.Context(), q+fmt.Sprintf(` ORDER BY a.id DESC LIMIT $%d`, len(args)), args...)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	defer rows.Close()
	var res listResponse
	res.Data = []Entry{}
	for rows.Next() {
		var (
			e       Entry
			actorID *uuid.UUID
			email   *string
		)
		if err := rows.Scan(&e.ID, &actorID, &email, &e.Action, &e.Entity, &e.EntityID, &e.Data, &e.CreatedAt); err != nil {
			apperr.Respond(c, err)
			return
		}
		if actorID != nil {
			e.Actor = &Actor{ID: *actorID}
			if email != nil {
				e.Actor.Email = *email
			}
		}
		e.CreatedAt = e.CreatedAt.UTC()
		res.Data = append(res.Data, e)
	}
	if err := rows.Err(); err != nil {
		apperr.Respond(c, err)
		return
	}
	if len(res.Data) > limit {
		res.Data = res.Data[:limit]
		next := strconv.FormatInt(res.Data[limit-1].ID, 10)
		res.Meta.NextCursor = &next
	}
	c.JSON(http.StatusOK, res)
}
