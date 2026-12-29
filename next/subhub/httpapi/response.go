// Package httpapi holds the HTTP pieces every Hub shares: response envelopes, gateway signatures, WebSocket session
// tracking, security headers and the process lifecycle. A Hub mounts its own routes on top.
package httpapi

import (
	"strconv"
	"strings"
	"unicode"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// RespondData writes {"data": payload}.
func RespondData(c *gin.Context, httpStatus int, payload any) {
	c.JSON(httpStatus, gin.H{"data": payload})
}

// RespondError writes a management API error: {"error": {"code", "message"}}.
func RespondError(c *gin.Context, httpStatus int, code, message string) {
	WriteHubError(c, &hubcore.HubError{HTTPStatus: httpStatus, Code: code, Message: message})
}

// WriteHubError writes e in the standard contract, with Retry-After when e carries a wait. It does not abort the
// handler chain; a middleware must call c.Abort itself.
func WriteHubError(c *gin.Context, e *hubcore.HubError) {
	if e.RetryAfterSec > 0 {
		c.Header("Retry-After", strconv.Itoa(e.RetryAfterSec))
	}
	c.Data(e.HTTPStatus, "application/json; charset=utf-8", e.Envelope())
}

// EnsureBilingual appends zhFallback to a message that carries no Chinese half of its own.
func EnsureBilingual(msg, zhFallback string) string {
	clean := strings.TrimSpace(msg)
	if clean == "" {
		return zhFallback
	}
	isHan := func(r rune) bool { return unicode.Is(unicode.Han, r) }
	if strings.Contains(clean, " / ") && strings.IndexFunc(clean, isHan) >= 0 {
		return clean
	}
	return clean + " / " + zhFallback
}
