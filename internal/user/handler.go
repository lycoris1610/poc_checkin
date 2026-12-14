package user

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/yourorg/checkin-api/internal/apperr"
)

const ctxKey = "current_user"

// SetCurrent stores the authenticated user on the request context.
func SetCurrent(c *gin.Context, u *User) { c.Set(ctxKey, u) }

// Current returns the authenticated user (set by auth middleware), or nil.
func Current(c *gin.Context) *User {
	if v, ok := c.Get(ctxKey); ok {
		if u, ok := v.(*User); ok {
			return u
		}
	}
	return nil
}

// Response bodies, for the OpenAPI spec.
type (
	userResponse struct {
		Data User `json:"data"`
	}
	listMeta struct {
		Total  int `json:"total"`
		Limit  int `json:"limit"`
		Offset int `json:"offset"`
	}
	userListResponse struct {
		Data []User   `json:"data"`
		Meta listMeta `json:"meta"`
	}
	roleResponse struct {
		Data Role `json:"data"`
	}
	roleListResponse struct {
		Data []Role `json:"data"`
	}
)

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// RegisterMe mounts self-service routes on an authenticated group.
func (h *Handler) RegisterMe(g *gin.RouterGroup) {
	g.GET("/me", h.me)
}

// RegisterAdmin mounts admin routes on a group already restricted to system_admin.
func (h *Handler) RegisterAdmin(g *gin.RouterGroup) {
	g.GET("/users", h.list)
	g.POST("/users", h.create)
	g.GET("/users/:id", h.get)
	g.PATCH("/users/:id", h.update)

	g.GET("/roles", h.listRoles)
	g.POST("/roles", h.createRole)
	g.PATCH("/roles/:id", h.updateRole)
}

// me godoc
//
//	@Summary	Current user
//	@Tags		me
//	@Produce	json
//	@Security	BearerAuth
//	@Success	200	{object}	userResponse
//	@Failure	401	{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure	403	{object}	apperr.Response	"ACCOUNT_DISABLED"
//	@Router		/me [get]
func (h *Handler) me(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"data": Current(c)})
}

// list godoc
//
//	@Summary	List users
//	@Tags		admin
//	@Produce	json
//	@Security	BearerAuth
//	@Param		q		query		string	false	"Matches email or name"
//	@Param		role	query		string	false	"Role code"
//	@Param		status	query		string	false	"active or disabled"
//	@Param		limit	query		int		false	"Page size"	default(20)
//	@Param		offset	query		int		false	"Offset"	default(0)
//	@Success	200		{object}	userListResponse
//	@Failure	401		{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure	403		{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure	422		{object}	apperr.Response	"VALIDATION_FAILED"
//	@Router		/admin/users [get]
func (h *Handler) list(c *gin.Context) {
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "20"))
	offset, _ := strconv.Atoi(c.DefaultQuery("offset", "0"))
	users, total, err := h.svc.List(c.Request.Context(), ListFilter{
		Query:    c.Query("q"),
		RoleCode: c.Query("role"),
		Status:   c.Query("status"),
		Limit:    limit,
		Offset:   offset,
	})
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": users, "meta": gin.H{"total": total, "limit": limit, "offset": offset}})
}

// get godoc
//
//	@Summary	Get a user
//	@Tags		admin
//	@Produce	json
//	@Security	BearerAuth
//	@Param		id	path		string	true	"User ID (UUID)"
//	@Success	200	{object}	userResponse
//	@Failure	401	{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure	403	{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure	404	{object}	apperr.Response	"NOT_FOUND"
//	@Router		/admin/users/{id} [get]
func (h *Handler) get(c *gin.Context) {
	id, ok := pathUUID(c)
	if !ok {
		return
	}
	u, err := h.svc.Get(c.Request.Context(), id)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": u})
}

// create godoc
//
//	@Summary		Create (provision) a user
//	@Description	Only provisioned users can sign in with Google.
//	@Tags			admin
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		CreateInput	true	"New user"
//	@Success		201		{object}	userResponse
//	@Failure		400		{object}	apperr.Response	"BAD_REQUEST"
//	@Failure		401		{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403		{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure		409		{object}	apperr.Response	"CONFLICT (email already exists)"
//	@Failure		422		{object}	apperr.Response	"VALIDATION_FAILED"
//	@Router			/admin/users [post]
func (h *Handler) create(c *gin.Context) {
	var in CreateInput
	if err := c.ShouldBindJSON(&in); err != nil {
		apperr.Respond(c, apperr.ErrBadRequest)
		return
	}
	u, err := h.svc.Create(c.Request.Context(), Current(c), in)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"data": u})
}

// update godoc
//
//	@Summary		Update a user
//	@Description	Only the fields sent are changed. Disabling a user or changing their role ends all their sessions.
//	@Tags			admin
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string		true	"User ID (UUID)"
//	@Param			body	body		UpdateInput	true	"Fields to change"
//	@Success		200		{object}	userResponse
//	@Failure		400		{object}	apperr.Response	"BAD_REQUEST"
//	@Failure		401		{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403		{object}	apperr.Response	"ACCOUNT_DISABLED, FORBIDDEN (not system_admin) or SYSTEM_ADMIN_MANAGED_BY_ENV (role/status of a system admin)"
//	@Failure		404		{object}	apperr.Response	"NOT_FOUND"
//	@Failure		422		{object}	apperr.Response	"VALIDATION_FAILED"
//	@Router			/admin/users/{id} [patch]
func (h *Handler) update(c *gin.Context) {
	id, ok := pathUUID(c)
	if !ok {
		return
	}
	var in UpdateInput
	if err := c.ShouldBindJSON(&in); err != nil {
		apperr.Respond(c, apperr.ErrBadRequest)
		return
	}
	u, err := h.svc.Update(c.Request.Context(), Current(c), id, in)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": u})
}

// listRoles godoc
//
//	@Summary	List roles
//	@Tags		admin
//	@Produce	json
//	@Security	BearerAuth
//	@Success	200	{object}	roleListResponse
//	@Failure	401	{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure	403	{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Router		/admin/roles [get]
func (h *Handler) listRoles(c *gin.Context) {
	roles, err := h.svc.ListRoles(c.Request.Context())
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": roles})
}

// createRole godoc
//
//	@Summary	Create a role
//	@Tags		admin
//	@Accept		json
//	@Produce	json
//	@Security	BearerAuth
//	@Param		body	body		RoleInput	true	"New role"
//	@Success	201		{object}	roleResponse
//	@Failure	400		{object}	apperr.Response	"BAD_REQUEST"
//	@Failure	401		{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure	403		{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure	409		{object}	apperr.Response	"CONFLICT (code already exists)"
//	@Failure	422		{object}	apperr.Response	"VALIDATION_FAILED"
//	@Router		/admin/roles [post]
func (h *Handler) createRole(c *gin.Context) {
	var in RoleInput
	if err := c.ShouldBindJSON(&in); err != nil {
		apperr.Respond(c, apperr.ErrBadRequest)
		return
	}
	r, err := h.svc.CreateRole(c.Request.Context(), Current(c), in)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"data": r})
}

// updateRole godoc
//
//	@Summary		Update a role
//	@Description	Changes name and description; the code cannot be changed.
//	@Tags			admin
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string		true	"Role ID (UUID)"
//	@Param			body	body		RoleInput	true	"Fields to change"
//	@Success		200		{object}	roleResponse
//	@Failure		400		{object}	apperr.Response	"BAD_REQUEST"
//	@Failure		401		{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403		{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure		404		{object}	apperr.Response	"NOT_FOUND"
//	@Failure		422		{object}	apperr.Response	"VALIDATION_FAILED"
//	@Router			/admin/roles/{id} [patch]
func (h *Handler) updateRole(c *gin.Context) {
	id, ok := pathUUID(c)
	if !ok {
		return
	}
	var in RoleInput
	if err := c.ShouldBindJSON(&in); err != nil {
		apperr.Respond(c, apperr.ErrBadRequest)
		return
	}
	r, err := h.svc.UpdateRole(c.Request.Context(), Current(c), id, in)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": r})
}

func pathUUID(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		apperr.Respond(c, apperr.ErrNotFound)
		return uuid.Nil, false
	}
	return id, true
}
