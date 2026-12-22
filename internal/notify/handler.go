package notify

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/yourorg/checkin-api/internal/apperr"
	"github.com/yourorg/checkin-api/internal/auth"
	"github.com/yourorg/checkin-api/internal/user"
)

// Response bodies, for the OpenAPI spec.
type (
	deviceResponse struct {
		Data Device `json:"data"`
	}
	notificationResponse struct {
		Data Notification `json:"data"`
	}
	inboxMeta struct {
		NextCursor  *string `json:"next_cursor"` // null on the last page
		UnreadCount int     `json:"unread_count"`
	}
	inboxResponse struct {
		Data []Notification `json:"data"`
		Meta inboxMeta      `json:"meta"`
	}
	readAllResult struct {
		Updated int64 `json:"updated"`
	}
	readAllResponse struct {
		Data readAllResult `json:"data"`
	}
	sendResponse struct {
		Data SendResult `json:"data"`
	}
)

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// Register mounts device and inbox routes on an authenticated group.
func (h *Handler) Register(g *gin.RouterGroup) {
	g.POST("/devices", h.registerDevice)
	g.DELETE("/devices/:token", h.removeDevice)
	g.GET("/notifications", h.inbox)
	g.POST("/notifications/read-all", h.readAll)
	g.POST("/notifications/:id/read", h.read)
}

// RegisterAdmin mounts admin routes on a group already restricted to system_admin.
func (h *Handler) RegisterAdmin(g *gin.RouterGroup) {
	g.POST("/notifications", h.send)
}

// registerDevice godoc
//
//	@Summary		Register this device for push
//	@Description	Call after login and whenever FCM rotates the token (onTokenRefresh). Upserts by fcm_token: a token registered by another account moves to this one. Also refreshes last_seen_at; devices unseen for DEVICE_STALE_AFTER (270 days) are removed.
//	@Tags			notifications
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		DeviceInput		true	"Device"
//	@Success		200		{object}	deviceResponse	"updated"
//	@Success		201		{object}	deviceResponse	"registered"
//	@Failure		400		{object}	apperr.Response	"BAD_REQUEST"
//	@Failure		401		{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403		{object}	apperr.Response	"ACCOUNT_DISABLED"
//	@Failure		422		{object}	apperr.Response	"VALIDATION_FAILED"
//	@Router			/devices [post]
func (h *Handler) registerDevice(c *gin.Context) {
	var in DeviceInput
	if err := c.ShouldBindJSON(&in); err != nil {
		apperr.Respond(c, apperr.ErrBadRequest)
		return
	}
	d, created, err := h.svc.RegisterDevice(c.Request.Context(), user.Current(c), auth.CurrentSession(c), in)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	c.JSON(status, gin.H{"data": d})
}

// removeDevice godoc
//
//	@Summary		Unregister a device
//	@Description	Call on logout, before discarding the tokens. Always 204, also when the token isn't registered.
//	@Tags			notifications
//	@Security		BearerAuth
//	@Param			token	path	string	true	"FCM token (URL-encoded)"
//	@Success		204
//	@Failure		401	{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403	{object}	apperr.Response	"ACCOUNT_DISABLED"
//	@Router			/devices/{token} [delete]
func (h *Handler) removeDevice(c *gin.Context) {
	if err := h.svc.RemoveDevice(c.Request.Context(), user.Current(c), c.Param("token")); err != nil {
		apperr.Respond(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// inbox godoc
//
//	@Summary		My notifications
//	@Description	Newest first. Follow meta.next_cursor until it is null. meta.unread_count is for the badge.
//	@Tags			notifications
//	@Produce		json
//	@Security		BearerAuth
//	@Param			cursor		query		string	false	"meta.next_cursor of the previous page"
//	@Param			limit		query		int		false	"Page size (max 100)"		default(30)
//	@Param			unread_only	query		bool	false	"Only unread notifications"	default(false)
//	@Success		200			{object}	inboxResponse
//	@Failure		401			{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403			{object}	apperr.Response	"ACCOUNT_DISABLED"
//	@Failure		422			{object}	apperr.Response	"VALIDATION_FAILED"
//	@Router			/notifications [get]
func (h *Handler) inbox(c *gin.Context) {
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", strconv.Itoa(defaultPageLimit)))
	unreadOnly, _ := strconv.ParseBool(c.Query("unread_only"))
	page, err := h.svc.Inbox(c.Request.Context(), user.Current(c), c.Query("cursor"), unreadOnly, limit)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	var next *string
	if page.NextCursor != "" {
		next = &page.NextCursor
	}
	c.JSON(http.StatusOK, gin.H{"data": page.Notifications, "meta": inboxMeta{NextCursor: next, UnreadCount: page.UnreadCount}})
}

// read godoc
//
//	@Summary		Mark a notification read
//	@Description	Idempotent: a second call keeps the first read_at.
//	@Tags			notifications
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string	true	"Notification ID (UUID)"
//	@Success		200	{object}	notificationResponse
//	@Failure		401	{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403	{object}	apperr.Response	"ACCOUNT_DISABLED"
//	@Failure		404	{object}	apperr.Response	"NOT_FOUND"
//	@Router			/notifications/{id}/read [post]
func (h *Handler) read(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		apperr.Respond(c, apperr.ErrNotFound)
		return
	}
	n, err := h.svc.MarkRead(c.Request.Context(), user.Current(c), id)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": n})
}

// readAll godoc
//
//	@Summary	Mark all my notifications read
//	@Tags		notifications
//	@Produce	json
//	@Security	BearerAuth
//	@Success	200	{object}	readAllResponse
//	@Failure	401	{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure	403	{object}	apperr.Response	"ACCOUNT_DISABLED"
//	@Router		/notifications/read-all [post]
func (h *Handler) readAll(c *gin.Context) {
	n, err := h.svc.MarkAllRead(c.Request.Context(), user.Current(c))
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": readAllResult{Updated: n}})
}

// send godoc
//
//	@Summary		Send a notification
//	@Description	To every active user of a role, or to the listed users (disabled ones are skipped). Each recipient gets an inbox entry, and a push is queued for each of their registered devices. Pushes carry data.notification_id and data.type, plus your data fields, for deep links.
//	@Tags			admin
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		SendInput	true	"Notification"
//	@Success		201		{object}	sendResponse
//	@Failure		400		{object}	apperr.Response	"BAD_REQUEST"
//	@Failure		401		{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403		{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (not system_admin)"
//	@Failure		422		{object}	apperr.Response	"VALIDATION_FAILED"
//	@Router			/admin/notifications [post]
func (h *Handler) send(c *gin.Context) {
	var in SendInput
	if err := c.ShouldBindJSON(&in); err != nil {
		apperr.Respond(c, apperr.ErrBadRequest)
		return
	}
	res, err := h.svc.Send(c.Request.Context(), user.Current(c), in)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"data": res})
}
