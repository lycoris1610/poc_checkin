// Package apperr defines the API error type and the single JSON error shape
// returned to clients: {"error": {"code": "...", "message": "...", "details": ...}}.
// Mobile clients should switch on Code, never on Message.
package apperr

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
)

type Error struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Details any    `json:"details,omitempty"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Response is the JSON body of every error response. It documents the shape for
// the OpenAPI spec; Respond writes the same structure.
type Response struct {
	Error Error `json:"error"`
}

func New(status int, code, msg string) *Error {
	return &Error{Status: status, Code: code, Message: msg}
}

func (e *Error) WithDetails(d any) *Error {
	c := *e
	c.Details = d
	return &c
}

var (
	ErrBadRequest      = New(http.StatusBadRequest, "BAD_REQUEST", "The request is invalid.")
	ErrValidation      = New(http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Some fields are invalid.")
	ErrUnauthenticated = New(http.StatusUnauthorized, "UNAUTHENTICATED", "Authentication is required.")
	ErrTokenExpired    = New(http.StatusUnauthorized, "TOKEN_EXPIRED", "The access token has expired.")
	ErrInvalidToken    = New(http.StatusUnauthorized, "INVALID_TOKEN", "The token is invalid.")
	ErrAccountDisabled = New(http.StatusForbidden, "ACCOUNT_DISABLED", "This account is disabled.")
	ErrNotProvisioned  = New(http.StatusForbidden, "NOT_PROVISIONED", "This account has not been added by an administrator.")
	ErrAccountMismatch = New(http.StatusForbidden, "ACCOUNT_MISMATCH", "This email is linked to a different Google account.")
	ErrForbidden       = New(http.StatusForbidden, "FORBIDDEN", "You do not have permission to do this.")
	ErrNotFound        = New(http.StatusNotFound, "NOT_FOUND", "The resource was not found.")
	ErrConflict        = New(http.StatusConflict, "CONFLICT", "The resource already exists.")
	ErrInternal        = New(http.StatusInternalServerError, "INTERNAL", "Something went wrong.")
)

// Respond writes err as JSON. Unknown errors are logged and reported as INTERNAL.
func Respond(c *gin.Context, err error) {
	var ae *Error
	if !errors.As(err, &ae) {
		slog.ErrorContext(c.Request.Context(), "unhandled error",
			"err", err, "path", c.FullPath(), "request_id", c.GetString("request_id"))
		ae = ErrInternal
	}
	c.AbortWithStatusJSON(ae.Status, Response{Error: *ae})
}
