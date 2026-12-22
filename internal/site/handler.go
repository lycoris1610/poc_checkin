package site

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/yourorg/checkin-api/internal/apperr"
	"github.com/yourorg/checkin-api/internal/user"
)

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

type siteResponse struct {
	Data Site `json:"data"`
}

type sitesResponse struct {
	Data []Site `json:"data"`
}

// RegisterMe mounts the routes for any signed-in user.
func (h *Handler) RegisterMe(g *gin.RouterGroup) {
	g.GET("/me/sites", h.mySites)
}

// RegisterAdmin mounts admin routes on a group already restricted to system_admin.
func (h *Handler) RegisterAdmin(g *gin.RouterGroup) {
	g.GET("/sites", h.list)
	g.POST("/sites", h.create)
	g.GET("/sites/:id", h.get)
	g.PATCH("/sites/:id", h.update)
}

// mySites godoc
//
//	@Summary		Active sites
//	@Description	The sites check-ins are expected at, so the app can warn before saving a check-in for a geofence template away from all of them. The server decides geofence_status when the check-in is saved.
//	@Tags			me
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	sitesResponse
//	@Failure		401	{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Router			/me/sites [get]
func (h *Handler) mySites(c *gin.Context) {
	h.respondList(c, true)
}

// list godoc
//
//	@Summary	List sites
//	@Tags		admin
//	@Produce	json
//	@Security	BearerAuth
//	@Param		active	query		bool	false	"Only active sites"
//	@Success	200		{object}	sitesResponse
//	@Failure	401		{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure	403		{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Router		/admin/sites [get]
func (h *Handler) list(c *gin.Context) {
	active, _ := strconv.ParseBool(c.Query("active"))
	h.respondList(c, active)
}

func (h *Handler) respondList(c *gin.Context, activeOnly bool) {
	ss, err := h.svc.List(c.Request.Context(), activeOnly)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, sitesResponse{Data: ss})
}

// create godoc
//
//	@Summary		Create a site
//	@Description	name, lat, lng and radius_m (10–50000 m) are required. Check-ins against templates with geofence=true are flagged outside when they are further than radius_m (plus GPS accuracy, up to radius_m) from every active site.
//	@Tags			admin
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		Input	true	"Site"
//	@Success		201		{object}	siteResponse
//	@Failure		400		{object}	apperr.Response	"BAD_REQUEST"
//	@Failure		401		{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403		{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure		422		{object}	apperr.Response	"VALIDATION_FAILED"
//	@Router			/admin/sites [post]
func (h *Handler) create(c *gin.Context) {
	var in Input
	if err := c.ShouldBindJSON(&in); err != nil {
		apperr.Respond(c, apperr.ErrBadRequest)
		return
	}
	s, err := h.svc.Create(c.Request.Context(), user.Current(c), in)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusCreated, siteResponse{Data: *s})
}

// get godoc
//
//	@Summary	Get a site
//	@Tags		admin
//	@Produce	json
//	@Security	BearerAuth
//	@Param		id	path		string	true	"Site ID (UUID)"
//	@Success	200	{object}	siteResponse
//	@Failure	401	{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure	403	{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure	404	{object}	apperr.Response	"NOT_FOUND"
//	@Router		/admin/sites/{id} [get]
func (h *Handler) get(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		apperr.Respond(c, apperr.ErrNotFound)
		return
	}
	s, err := h.svc.Get(c.Request.Context(), id)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, siteResponse{Data: *s})
}

// update godoc
//
//	@Summary		Update a site
//	@Description	Only the fields sent are changed. Sites are never deleted: set is_active to false. Check-ins already saved keep the site and geofence_status worked out when they were saved.
//	@Tags			admin
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string	true	"Site ID (UUID)"
//	@Param			body	body		Input	true	"Fields to change"
//	@Success		200		{object}	siteResponse
//	@Failure		400		{object}	apperr.Response	"BAD_REQUEST"
//	@Failure		401		{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403		{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure		404		{object}	apperr.Response	"NOT_FOUND"
//	@Failure		422		{object}	apperr.Response	"VALIDATION_FAILED"
//	@Router			/admin/sites/{id} [patch]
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
	s, err := h.svc.Update(c.Request.Context(), user.Current(c), id, in)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, siteResponse{Data: *s})
}
