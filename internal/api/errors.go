package api

import (
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
)

// detailError is the single API error shape: {"detail": "..."} with an
// HTTP status. It replaces Huma's default RFC9457 ErrorModel (and its
// application/problem+json content type) so every framework- and
// handler-produced error matches the Python/FastAPI shape.
type detailError struct {
	status int
	Detail string `json:"detail"`
}

func (e *detailError) Error() string  { return e.Detail }
func (e *detailError) GetStatus() int { return e.status }

// ContentType keeps application/json (never application/problem+json).
func (e *detailError) ContentType(ct string) string { return "application/json" }

func init() {
	// Arrays are never null on the wire (Python always emits []), so the
	// generated spec must not advertise nullability for slice fields.
	// Runtime side: handlers/converters always initialize slice fields
	// non-nil (make/[]T{}), since a nil Go slice still marshals as null.
	huma.DefaultArrayNullable = false
	huma.NewError = func(status int, msg string, errs ...error) huma.StatusError {
		detail := msg
		if len(errs) > 0 {
			parts := make([]string, 0, len(errs))
			for _, err := range errs {
				if err == nil {
					continue
				}
				parts = append(parts, err.Error())
			}
			if len(parts) > 0 {
				detail = strings.Join(parts, "; ")
			}
		}
		return &detailError{status: status, Detail: detail}
	}
	huma.NewErrorWithContext = func(_ huma.Context, status int, msg string, errs ...error) huma.StatusError {
		return huma.NewError(status, msg, errs...)
	}
}

// httpErr builds a detail error with an explicit status (the Python
// HTTPException(status_code=..., detail=...) equivalent).
func httpErr(status int, detail string) error {
	return &detailError{status: status, Detail: detail}
}

func errNotFound(detail string) error   { return httpErr(http.StatusNotFound, detail) }
func errBadRequest(detail string) error { return httpErr(http.StatusBadRequest, detail) }
func errUnprocessable(detail string) error {
	return httpErr(http.StatusUnprocessableEntity, detail)
}
