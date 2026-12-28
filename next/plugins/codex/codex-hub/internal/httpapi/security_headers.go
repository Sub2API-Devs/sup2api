package httpapi

import (
	"strings"

	"github.com/gin-gonic/gin"
)

func securityHeadersMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		hdr := c.Writer.Header()
		hdr.Set("X-Content-Type-Options", "nosniff")
		hdr.Set("X-Frame-Options", "DENY")
		hdr.Set("Referrer-Policy", "no-referrer")

		reqPath := c.Request.URL.Path
		if isAPIDataplaneNoStorePath(reqPath) {
			hdr.Set("Cache-Control", "no-store")
		}
		c.Next()
	}
}

func isAPIDataplaneNoStorePath(p string) bool {
	return p == "/api" || strings.HasPrefix(p, "/api/") ||
		p == "/v1" || strings.HasPrefix(p, "/v1/")
}
