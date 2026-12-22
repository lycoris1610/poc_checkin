package checkin

import (
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/yourorg/checkin-api/internal/apperr"
	"github.com/yourorg/checkin-api/internal/user"
)

type attachmentResponse struct {
	Data Attachment `json:"data"`
}

// multipartOverhead is room for the form fields and boundaries around the file.
const multipartOverhead = 1 << 20

// upload godoc
//
//	@Summary		Add a photo to a check-in
//	@Description	multipart/form-data. Send the check-in (PUT) first. Photos are write-once: the same id and content again returns 200 with the stored photo; a different photo under an id already used returns 409 ATTACHMENT_IMMUTABLE. There is no way to replace or delete a photo. Accepts JPEG, PNG, HEIC and WebP up to MAX_UPLOAD_BYTES (10 MiB by default). Updates the check-in's media_complete.
//	@Tags			checkins
//	@Accept			mpfd
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id			path		string				true	"Check-in ID (UUID)"
//	@Param			id			formData	string				true	"Photo ID (client-generated UUID)"
//	@Param			item_id		formData	string				true	"Photo item of the check-in's template"
//	@Param			taken_at	formData	string				true	"When the photo was taken (RFC 3339)"
//	@Param			sha256		formData	string				true	"SHA-256 of the file, 64 lowercase hex characters"
//	@Param			lat			formData	number				false	"Latitude where the photo was taken (with lng)"
//	@Param			lng			formData	number				false	"Longitude where the photo was taken (with lat)"
//	@Param			file		formData	file				true	"The image"
//	@Success		200			{object}	attachmentResponse	"already stored"
//	@Success		201			{object}	attachmentResponse	"stored"
//	@Failure		400			{object}	apperr.Response		"BAD_REQUEST"
//	@Failure		401			{object}	apperr.Response		"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403			{object}	apperr.Response		"ACCOUNT_DISABLED or FORBIDDEN (another user's check-in)"
//	@Failure		404			{object}	apperr.Response		"NOT_FOUND (check-in not sent yet)"
//	@Failure		409			{object}	apperr.Response		"ATTACHMENT_IMMUTABLE"
//	@Failure		413			{object}	apperr.Response		"ATTACHMENT_TOO_LARGE"
//	@Failure		415			{object}	apperr.Response		"UNSUPPORTED_MEDIA_TYPE"
//	@Failure		422			{object}	apperr.Response		"VALIDATION_FAILED or CHECKIN_TIME_IN_FUTURE"
//	@Failure		429			{object}	apperr.Response		"RATE_LIMITED (see Retry-After)"
//	@Router			/checkins/{id}/attachments [post]
func (h *Handler) upload(c *gin.Context) {
	checkinID, ok := pathUUID(c)
	if !ok {
		return
	}
	max := h.svc.cfg.MaxUploadBytes
	tooLarge := ErrAttachmentTooLarge.WithDetails(map[string]int64{"max_bytes": max})
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, max+multipartOverhead)
	if err := c.Request.ParseMultipartForm(8 << 20); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			apperr.Respond(c, tooLarge)
			return
		}
		apperr.Respond(c, apperr.ErrBadRequest)
		return
	}
	defer c.Request.MultipartForm.RemoveAll()

	in := UploadInput{SHA256: strings.ToLower(strings.TrimSpace(c.PostForm("sha256")))}
	errs := map[string]string{}
	parseID := func(field string) uuid.UUID {
		v := strings.TrimSpace(c.PostForm(field))
		if v == "" {
			return uuid.Nil
		}
		id, err := uuid.Parse(v)
		if err != nil {
			errs[field] = "must be a UUID"
		}
		return id
	}
	in.ID = parseID("id")
	in.ItemID = parseID("item_id")
	if v := strings.TrimSpace(c.PostForm("taken_at")); v != "" {
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			in.TakenAt = &t
		} else {
			errs["taken_at"] = "must be an RFC 3339 time"
		}
	}
	parseFloat := func(field string) *float64 {
		v := strings.TrimSpace(c.PostForm(field))
		if v == "" {
			return nil
		}
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			errs[field] = "must be a number"
			return nil
		}
		return &f
	}
	in.Lat, in.Lng = parseFloat("lat"), parseFloat("lng")
	if len(errs) > 0 {
		apperr.Respond(c, apperr.ErrValidation.WithDetails(errs))
		return
	}

	if fh, err := c.FormFile("file"); err == nil {
		if fh.Size > max {
			apperr.Respond(c, tooLarge)
			return
		}
		f, err := fh.Open()
		if err != nil {
			apperr.Respond(c, err)
			return
		}
		in.Data, err = io.ReadAll(io.LimitReader(f, max+1))
		f.Close()
		if err != nil {
			apperr.Respond(c, err)
			return
		}
	}

	created, a, err := h.svc.Upload(c.Request.Context(), user.Current(c), checkinID, in)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	c.JSON(status, gin.H{"data": a})
}

// download godoc
//
//	@Summary		Download a photo
//	@Description	Streams the image to the check-in's owner or a system admin (anyone else gets 404). Photos never change, so responses carry an ETag (the SHA-256) and may be cached privately for good; If-None-Match returns 304. With S3 storage and S3_PRESIGNED_DOWNLOADS=true it redirects (302) to a 5-minute signed bucket link instead.
//	@Tags			checkins
//	@Produce		image/jpeg,image/png,image/heic,image/webp
//	@Security		BearerAuth
//	@Param			id	path	string	true	"Photo ID (UUID)"
//	@Success		200	{file}	binary
//	@Success		302	"redirect to a short-lived storage link"
//	@Success		304	"not modified"
//	@Failure		401	{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		403	{object}	apperr.Response	"ACCOUNT_DISABLED"
//	@Failure		404	{object}	apperr.Response	"NOT_FOUND"
//	@Router			/attachments/{id} [get]
func (h *Handler) download(c *gin.Context) {
	id, ok := pathUUID(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	a, err := h.svc.FindAttachment(ctx, user.Current(c), id)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	if u, err := h.svc.AttachmentURL(ctx, a); err != nil {
		apperr.Respond(c, err)
		return
	} else if u != "" {
		c.Redirect(http.StatusFound, u)
		return
	}

	etag := `"` + a.SHA256 + `"`
	hdr := c.Writer.Header()
	hdr.Set("ETag", etag)
	hdr.Set("Cache-Control", "private, max-age=31536000, immutable")
	if inm := c.GetHeader("If-None-Match"); inm == etag || inm == "*" {
		c.Status(http.StatusNotModified)
		return
	}
	rc, err := h.svc.OpenAttachment(ctx, a)
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	defer rc.Close()
	ext, _ := mime.ExtensionsByType(a.ContentType)
	name := a.ID.String()
	if len(ext) > 0 {
		name += ext[0]
	}
	hdr.Set("Content-Type", a.ContentType)
	hdr.Set("Content-Length", strconv.FormatInt(a.SizeBytes, 10))
	hdr.Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": name}))
	hdr.Set("X-Content-Type-Options", "nosniff")
	c.Status(http.StatusOK)
	if _, err := io.Copy(c.Writer, rc); err != nil {
		slog.WarnContext(ctx, "photo download interrupted", "attachment_id", a.ID, "err", err)
	}
}
