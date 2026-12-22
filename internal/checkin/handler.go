package checkin

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/yourorg/checkin-api/internal/apperr"
	"github.com/yourorg/checkin-api/internal/user"
)

// Response bodies, for the OpenAPI spec.
type (
	putResponse struct {
		Data   Checkin `json:"data"`
		Result string  `json:"result" enums:"created,updated,unchanged"`
	}
	checkinResponse struct {
		Data Checkin `json:"data"`
	}
	changedMeta struct {
		NextCursor *string   `json:"next_cursor"` // null on the last page
		ServerTime time.Time `json:"server_time"` // use as updated_since next time
	}
	checkinListResponse struct {
		Data []Checkin   `json:"data"`
		Meta changedMeta `json:"meta"`
	}
	syncRequest struct {
		Checkins []SyncItem `json:"checkins"`
	}
	syncResponse struct {
		Results []SyncResult `json:"results"`
	}
	revisionListResponse struct {
		Data []Revision `json:"data"`
	}
)

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// Register mounts the check-in routes on an authenticated group.
// uploadLimit runs before photo uploads (rate limiting).
func (h *Handler) Register(g *gin.RouterGroup, uploadLimit ...gin.HandlerFunc) {
	g.GET("/checkins", h.list)
	g.POST("/checkins/sync", h.sync)
	g.PUT("/checkins/:id", h.put)
	g.GET("/checkins/:id", h.get)
	g.GET("/checkins/:id/revisions", h.revisions)
	g.POST("/checkins/:id/attachments", append(uploadLimit, h.upload)...)
	g.GET("/attachments/:id", h.download)
}

func meta(c *gin.Context) Meta {
	m := Meta{
		DeviceID:   truncate(c.GetHeader("X-Device-ID"), 200),
		AppVersion: truncate(c.GetHeader("X-App-Version"), 50),
	}
	if t, err := time.Parse(time.RFC3339Nano, c.GetHeader("X-Device-Time")); err == nil {
		m.DeviceTime = &t
	}
	return m
}

// put godoc
//
//	@Summary		Create or edit a check-in
//	@Description	The client generates the id (UUID v7). Sending the same check-in again returns 200 with result "unchanged". Send base_revision = the revision last seen (0 for new). An edit older than the server's copy returns 409 CHECKIN_CONFLICT with the server's copy in error.details.server; the losing edit is kept in the revision history. Optional headers: X-Device-ID, X-App-Version, X-Device-Time (the device clock at sending, RFC 3339).
//	@Tags			checkins
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string			true	"Check-in ID (client-generated UUID)"
//	@Param			body	body		PutInput		true	"Check-in"
//	@Success		200		{object}	putResponse		"updated or unchanged"
//	@Success		201		{object}	putResponse		"created"
//	@Failure		400		{object}	apperr.Response	"BAD_REQUEST"
//	@Failure		401		{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403		{object}	apperr.Response	"ACCOUNT_DISABLED or FORBIDDEN (another user's check-in)"
//	@Failure		409		{object}	apperr.Response	"CHECKIN_CONFLICT"
//	@Failure		422		{object}	apperr.Response	"VALIDATION_FAILED, LOCATION_REQUIRED or CHECKIN_TIME_IN_FUTURE"
//	@Router			/checkins/{id} [put]
func (h *Handler) put(c *gin.Context) {
	id, ok := pathUUID(c)
	if !ok {
		return
	}
	var in PutInput
	if err := c.ShouldBindJSON(&in); err != nil {
		apperr.Respond(c, apperr.ErrBadRequest)
		return
	}
	result, ck, err := h.svc.Put(c.Request.Context(), user.Current(c), id, in, meta(c))
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	switch result {
	case ResultConflict:
		apperr.Respond(c, ErrConflict.WithDetails(gin.H{"server": ck}))
	case ResultCreated:
		c.JSON(http.StatusCreated, gin.H{"data": ck, "result": result})
	default:
		c.JSON(http.StatusOK, gin.H{"data": ck, "result": result})
	}
}

// sync godoc
//
//	@Summary		Send a batch of check-ins
//	@Description	Up to 50 check-ins, each applied as PUT /checkins/{id} would be, in order. One result per item: created, updated, unchanged, conflict (with the server's copy) or rejected (with the error). A rejected item doesn't stop the others.
//	@Tags			checkins
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		syncRequest	true	"Check-ins"
//	@Success		200		{object}	syncResponse
//	@Failure		400		{object}	apperr.Response	"BAD_REQUEST"
//	@Failure		401		{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403		{object}	apperr.Response	"ACCOUNT_DISABLED"
//	@Failure		422		{object}	apperr.Response	"VALIDATION_FAILED (more than 50 items)"
//	@Router			/checkins/sync [post]
func (h *Handler) sync(c *gin.Context) {
	var body struct {
		Checkins []json.RawMessage `json:"checkins"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		apperr.Respond(c, apperr.ErrBadRequest)
		return
	}
	if len(body.Checkins) > maxBatch {
		apperr.Respond(c, apperr.ErrValidation.WithDetails(map[string]string{
			"checkins": "at most " + strconv.Itoa(maxBatch) + " per request"}))
		return
	}
	// Decode items one by one so a malformed item is rejected on its own.
	var (
		items   []SyncItem
		results = make([]SyncResult, len(body.Checkins))
		pos     []int // index in results of each item in items
	)
	for i, raw := range body.Checkins {
		var it SyncItem
		if err := json.Unmarshal(raw, &it); err != nil || it.ID == uuid.Nil {
			var idOnly struct {
				ID uuid.UUID `json:"id"`
			}
			_ = json.Unmarshal(raw, &idOnly)
			results[i] = SyncResult{ID: idOnly.ID, Result: ResultRejected, Error: apperr.ErrBadRequest}
			continue
		}
		items = append(items, it)
		pos = append(pos, i)
	}
	done, err := h.svc.Sync(c.Request.Context(), user.Current(c), items, meta(c))
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	for j, r := range done {
		results[pos[j]] = r
	}
	c.JSON(http.StatusOK, gin.H{"results": results})
}

// list godoc
//
//	@Summary		My check-ins changed since a time (delta sync)
//	@Description	Check-ins changed after updated_since, oldest change first. Follow meta.next_cursor (keeping updated_since) until it is null, then store meta.server_time and send it as updated_since next time; never use the device clock for this. Without updated_since, returns all.
//	@Tags			checkins
//	@Produce		json
//	@Security		BearerAuth
//	@Param			updated_since	query		string	false	"RFC 3339 time from a previous meta.server_time"
//	@Param			cursor			query		string	false	"meta.next_cursor of the previous page"
//	@Param			limit			query		int		false	"Page size (max 200)"	default(50)
//	@Success		200				{object}	checkinListResponse
//	@Failure		401				{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403				{object}	apperr.Response	"ACCOUNT_DISABLED"
//	@Failure		422				{object}	apperr.Response	"VALIDATION_FAILED"
//	@Router			/checkins [get]
func (h *Handler) list(c *gin.Context) {
	var since *time.Time
	if v := c.Query("updated_since"); v != "" {
		t, err := time.Parse(time.RFC3339Nano, v)
		if err != nil {
			apperr.Respond(c, apperr.ErrValidation.WithDetails(map[string]string{
				"updated_since": "must be an RFC 3339 time"}))
			return
		}
		since = &t
	}
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", strconv.Itoa(defaultLimit)))
	page, err := h.svc.ListChanged(c.Request.Context(), user.Current(c), since, c.Query("cursor"), limit)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	var next *string
	if page.NextCursor != "" {
		next = &page.NextCursor
	}
	c.JSON(http.StatusOK, gin.H{"data": page.Checkins, "meta": changedMeta{NextCursor: next, ServerTime: page.ServerTime}})
}

// get godoc
//
//	@Summary	Get one of my check-ins
//	@Tags		checkins
//	@Produce	json
//	@Security	BearerAuth
//	@Param		id	path		string	true	"Check-in ID (UUID)"
//	@Success	200	{object}	checkinResponse
//	@Failure	401	{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure	403	{object}	apperr.Response	"ACCOUNT_DISABLED"
//	@Failure	404	{object}	apperr.Response	"NOT_FOUND"
//	@Router		/checkins/{id} [get]
func (h *Handler) get(c *gin.Context) {
	id, ok := pathUUID(c)
	if !ok {
		return
	}
	ck, err := h.svc.Get(c.Request.Context(), user.Current(c), id)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": ck})
}

// revisions godoc
//
//	@Summary		Edit history of one of my check-ins
//	@Description	Earlier versions, newest first. reason "edited" = a version an accepted edit replaced; "conflict_lost" = an edit that arrived older than the server's copy and was not applied.
//	@Tags			checkins
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string	true	"Check-in ID (UUID)"
//	@Success		200	{object}	revisionListResponse
//	@Failure		401	{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403	{object}	apperr.Response	"ACCOUNT_DISABLED"
//	@Failure		404	{object}	apperr.Response	"NOT_FOUND"
//	@Router			/checkins/{id}/revisions [get]
func (h *Handler) revisions(c *gin.Context) {
	id, ok := pathUUID(c)
	if !ok {
		return
	}
	revs, err := h.svc.Revisions(c.Request.Context(), user.Current(c), id)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": revs})
}

func pathUUID(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		apperr.Respond(c, apperr.ErrNotFound)
		return uuid.Nil, false
	}
	return id, true
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
