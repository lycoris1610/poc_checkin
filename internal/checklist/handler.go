package checklist

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/yourorg/checkin-api/internal/apperr"
	"github.com/yourorg/checkin-api/internal/user"
)

// Response bodies, for the OpenAPI spec.
type (
	templateResponse struct {
		Data Template `json:"data"`
	}
	templateListResponse struct {
		Data []Template `json:"data"`
	}
)

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// RegisterMe mounts self-service routes on an authenticated group.
func (h *Handler) RegisterMe(g *gin.RouterGroup) {
	g.GET("/me/templates", h.myTemplates)
}

// RegisterAdmin mounts admin routes on a group already restricted to system_admin.
func (h *Handler) RegisterAdmin(g *gin.RouterGroup) {
	g.GET("/templates", h.list)
	g.POST("/templates", h.create)
	g.GET("/templates/:id", h.get)
	g.PATCH("/templates/:id", h.update)
	g.POST("/templates/:id/items", h.addItem)
	g.PATCH("/templates/:id/items/:item_id", h.updateItem)
	g.DELETE("/templates/:id/items/:item_id", h.archiveItem)
}

// myTemplates godoc
//
//	@Summary		My checklist templates
//	@Description	Active templates for the current user's role, with their current (not archived) items in display order. Record each template's version with a check-in.
//	@Tags			me
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	templateListResponse
//	@Failure		401	{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403	{object}	apperr.Response	"ACCOUNT_DISABLED"
//	@Router			/me/templates [get]
func (h *Handler) myTemplates(c *gin.Context) {
	ts, err := h.svc.ForRole(c.Request.Context(), user.Current(c).Role.ID)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": ts})
}

// list godoc
//
//	@Summary	List checklist templates
//	@Tags		admin
//	@Produce	json
//	@Security	BearerAuth
//	@Param		role				query		string	false	"Role code"
//	@Param		active				query		bool	false	"Only active (true) or inactive (false) templates"
//	@Param		include_archived	query		bool	false	"Include archived items"	default(false)
//	@Success	200					{object}	templateListResponse
//	@Failure	401					{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure	403					{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure	422					{object}	apperr.Response	"VALIDATION_FAILED"
//	@Router		/admin/templates [get]
func (h *Handler) list(c *gin.Context) {
	f := ListFilter{RoleCode: c.Query("role")}
	if v, ok := c.GetQuery("active"); ok {
		b, err := strconv.ParseBool(v)
		if err != nil {
			apperr.Respond(c, apperr.ErrValidation.WithDetails(map[string]string{"active": "must be true or false"}))
			return
		}
		f.Active = &b
	}
	ts, err := h.svc.List(c.Request.Context(), f, queryBool(c, "include_archived"))
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": ts})
}

// get godoc
//
//	@Summary	Get a checklist template
//	@Tags		admin
//	@Produce	json
//	@Security	BearerAuth
//	@Param		id					path		string	true	"Template ID (UUID)"
//	@Param		include_archived	query		bool	false	"Include archived items"	default(false)
//	@Success	200					{object}	templateResponse
//	@Failure	401					{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure	403					{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure	404					{object}	apperr.Response	"NOT_FOUND"
//	@Router		/admin/templates/{id} [get]
func (h *Handler) get(c *gin.Context) {
	id, ok := pathUUID(c, "id")
	if !ok {
		return
	}
	t, err := h.svc.Get(c.Request.Context(), id, queryBool(c, "include_archived"))
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": t})
}

// create godoc
//
//	@Summary		Create a checklist template
//	@Description	Creates a template for a role, optionally with its items. Starts at version 1. Item options depend on item_type: text {max_length}, number {min, max}, select {choices, multiple}, photo {min_count, max_count}, checkbox none.
//	@Tags			admin
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		CreateTemplateInput	true	"New template"
//	@Success		201		{object}	templateResponse
//	@Failure		400		{object}	apperr.Response	"BAD_REQUEST"
//	@Failure		401		{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403		{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure		422		{object}	apperr.Response	"VALIDATION_FAILED"
//	@Router			/admin/templates [post]
func (h *Handler) create(c *gin.Context) {
	var in CreateTemplateInput
	if err := c.ShouldBindJSON(&in); err != nil {
		apperr.Respond(c, apperr.ErrBadRequest)
		return
	}
	t, err := h.svc.CreateTemplate(c.Request.Context(), user.Current(c), in)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"data": t})
}

// update godoc
//
//	@Summary		Update a checklist template
//	@Description	Only the fields sent are changed. The version goes up by 1 when anything changes. Set is_active to false to hide a template from users; templates are never deleted.
//	@Tags			admin
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string				true	"Template ID (UUID)"
//	@Param			body	body		UpdateTemplateInput	true	"Fields to change"
//	@Success		200		{object}	templateResponse
//	@Failure		400		{object}	apperr.Response	"BAD_REQUEST"
//	@Failure		401		{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403		{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure		404		{object}	apperr.Response	"NOT_FOUND"
//	@Failure		422		{object}	apperr.Response	"VALIDATION_FAILED"
//	@Router			/admin/templates/{id} [patch]
func (h *Handler) update(c *gin.Context) {
	id, ok := pathUUID(c, "id")
	if !ok {
		return
	}
	var in UpdateTemplateInput
	if err := c.ShouldBindJSON(&in); err != nil {
		apperr.Respond(c, apperr.ErrBadRequest)
		return
	}
	t, err := h.svc.UpdateTemplate(c.Request.Context(), user.Current(c), id, in)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": t})
}

// addItem godoc
//
//	@Summary		Add an item to a template
//	@Description	Appends the item (or places it at sort_order) and raises the template version by 1. Returns the whole template.
//	@Tags			admin
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string		true	"Template ID (UUID)"
//	@Param			body	body		ItemInput	true	"New item"
//	@Success		201		{object}	templateResponse
//	@Failure		400		{object}	apperr.Response	"BAD_REQUEST"
//	@Failure		401		{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403		{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure		404		{object}	apperr.Response	"NOT_FOUND"
//	@Failure		422		{object}	apperr.Response	"VALIDATION_FAILED"
//	@Router			/admin/templates/{id}/items [post]
func (h *Handler) addItem(c *gin.Context) {
	id, ok := pathUUID(c, "id")
	if !ok {
		return
	}
	var in ItemInput
	if err := c.ShouldBindJSON(&in); err != nil {
		apperr.Respond(c, apperr.ErrBadRequest)
		return
	}
	t, err := h.svc.AddItem(c.Request.Context(), user.Current(c), id, in)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"data": t})
}

// updateItem godoc
//
//	@Summary		Update a template item
//	@Description	Changes label, options, is_required or sort_order. item_type can't be changed. Raises the template version by 1 when anything changes. Returns the whole template.
//	@Tags			admin
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string			true	"Template ID (UUID)"
//	@Param			item_id	path		string			true	"Item ID (UUID)"
//	@Param			body	body		UpdateItemInput	true	"Fields to change"
//	@Success		200		{object}	templateResponse
//	@Failure		400		{object}	apperr.Response	"BAD_REQUEST"
//	@Failure		401		{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403		{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure		404		{object}	apperr.Response	"NOT_FOUND (template, or item missing or archived)"
//	@Failure		422		{object}	apperr.Response	"VALIDATION_FAILED"
//	@Router			/admin/templates/{id}/items/{item_id} [patch]
func (h *Handler) updateItem(c *gin.Context) {
	id, ok := pathUUID(c, "id")
	if !ok {
		return
	}
	itemID, ok := pathUUID(c, "item_id")
	if !ok {
		return
	}
	var in UpdateItemInput
	if err := c.ShouldBindJSON(&in); err != nil {
		apperr.Respond(c, apperr.ErrBadRequest)
		return
	}
	t, err := h.svc.UpdateItem(c.Request.Context(), user.Current(c), id, itemID, in)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": t})
}

// archiveItem godoc
//
//	@Summary		Archive a template item
//	@Description	Removes the item from the template going forward; past check-ins keep their answers. Raises the template version by 1. Returns the whole template.
//	@Tags			admin
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string	true	"Template ID (UUID)"
//	@Param			item_id	path		string	true	"Item ID (UUID)"
//	@Success		200		{object}	templateResponse
//	@Failure		401		{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403		{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure		404		{object}	apperr.Response	"NOT_FOUND (template, or item missing or already archived)"
//	@Router			/admin/templates/{id}/items/{item_id} [delete]
func (h *Handler) archiveItem(c *gin.Context) {
	id, ok := pathUUID(c, "id")
	if !ok {
		return
	}
	itemID, ok := pathUUID(c, "item_id")
	if !ok {
		return
	}
	t, err := h.svc.ArchiveItem(c.Request.Context(), user.Current(c), id, itemID)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": t})
}

func pathUUID(c *gin.Context, name string) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param(name))
	if err != nil {
		apperr.Respond(c, apperr.ErrNotFound)
		return uuid.Nil, false
	}
	return id, true
}

func queryBool(c *gin.Context, name string) bool {
	b, _ := strconv.ParseBool(c.Query(name))
	return b
}
