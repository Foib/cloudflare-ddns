package cloudflare

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Detail is one problem reported by the API.
type Detail struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Error is a failure reported by the API.
type Error struct {
	Status  int
	Details []Detail
}

func (e *Error) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Cloudflare returned %d %s", e.Status, http.StatusText(e.Status))
	for i, d := range e.Details {
		separator := ", "
		if i == 0 {
			separator = ": "
		}

		fmt.Fprintf(&b, "%s%s (code %d)", separator, d.Message, d.Code)
	}

	if e.concernsToken() {
		b.WriteString("; check that the token is valid and has DNS Write for this zone, and Zone Read if zone_id is not set")
	}

	return b.String()
}

func (e *Error) concernsToken() bool {
	if e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden {
		return true
	}

	for _, d := range e.Details {
		// Sent with status 400 for a token that is malformed or incomplete.
		if d.Code == 6003 || d.Code == 9106 {
			return true
		}
	}

	return false
}

// IsTokenError reports whether Cloudflare rejected the token or found that it
// lacks a permission.
func IsTokenError(err error) bool {
	apiErr, ok := errors.AsType[*Error](err)
	return ok && apiErr.concernsToken()
}

// RateLimitError means requests are blocked until the given time.
type RateLimitError struct{ Until time.Time }

func (e *RateLimitError) Error() string {
	return "Cloudflare rate limit reached, no requests until " + e.Until.Format(time.TimeOnly)
}

// networkError means no complete response was received.
type networkError struct{ err error }

func (e *networkError) Error() string { return e.err.Error() }
func (e *networkError) Unwrap() error { return e.err }

// temporary reports whether repeating the request might work.
func temporary(err error) bool {
	if _, ok := errors.AsType[*networkError](err); ok {
		return true
	}

	apiErr, ok := errors.AsType[*Error](err)
	return ok && apiErr.Status >= 500
}
