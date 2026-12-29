// Package webui serves a Hub's built admin console: static assets plus the SPA index.html fallback, without
// hijacking the /api, /v1 and /healthz routes. The Hub itself embeds the files.
package webui

import (
	"embed"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"

	"github.com/gin-gonic/gin"
)

const indexHTMLCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'self'; frame-ancestors 'none'"

// RegisterEmbeddedSPA mounts the console embedded under subDir, e.g. "dist". It panics when index.html is missing,
// which is a build error.
func RegisterEmbeddedSPA(r *gin.Engine, embedded embed.FS, subDir string) {
	sub, err := fs.Sub(embedded, subDir)
	if err != nil {
		panic("webui: missing embedded directory " + subDir + ": " + err.Error())
	}
	RegisterSPAFromFS(r, sub)
}

// RegisterSPAFromFS mounts the console whose index.html is at the root of distFS.
func RegisterSPAFromFS(r *gin.Engine, distFS fs.FS) {
	indexHTML, err := fs.ReadFile(distFS, "index.html")
	if err != nil {
		panic("webui: missing index.html: " + err.Error())
	}

	r.NoRoute(func(c *gin.Context) {
		handleSPARequest(c, distFS, indexHTML)
	})
}

func handleSPARequest(c *gin.Context, distFS fs.FS, indexHTML []byte) {
	reqPath := c.Request.URL.Path
	if isReservedBackendPath(reqPath) {
		writeNotFoundJSON(c)
		return
	}
	if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
		writeNotFoundJSON(c)
		return
	}

	cleanName := strings.TrimPrefix(path.Clean("/"+reqPath), "/")
	if cleanName == "" || cleanName == "index.html" {
		serveIndexHTML(c, indexHTML)
		return
	}
	if data, ok := readStaticAsset(distFS, cleanName); ok {
		serveStaticAsset(c, cleanName, data)
		return
	}
	if strings.HasPrefix(cleanName, "assets/") || path.Ext(cleanName) != "" {
		c.Status(http.StatusNotFound)
		return
	}
	serveIndexHTML(c, indexHTML)
}

func readStaticAsset(distFS fs.FS, cleanName string) ([]byte, bool) {
	info, err := fs.Stat(distFS, cleanName)
	if err != nil || info.IsDir() {
		return nil, false
	}
	data, err := fs.ReadFile(distFS, cleanName)
	if err != nil {
		return nil, false
	}
	return data, true
}

func isReservedBackendPath(p string) bool {
	return p == "/api" || strings.HasPrefix(p, "/api/") ||
		p == "/v1" || strings.HasPrefix(p, "/v1/") ||
		p == "/healthz" || strings.HasPrefix(p, "/healthz/")
}

func writeNotFoundJSON(c *gin.Context) {
	c.JSON(http.StatusNotFound, gin.H{
		"error": gin.H{
			"code":    "not_found",
			"message": "route not found",
		},
	})
}

func serveStaticAsset(c *gin.Context, name string, data []byte) {
	ct := detectAssetContentType(name, data)
	if strings.HasPrefix(name, "assets/") {
		c.Header("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		c.Header("Cache-Control", "no-cache")
	}
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("X-Frame-Options", "DENY")
	c.Header("Referrer-Policy", "no-referrer")
	if c.Request.Method == http.MethodHead {
		c.Header("Content-Type", ct)
		c.Status(http.StatusOK)
		return
	}
	c.Data(http.StatusOK, ct, data)
}

func serveIndexHTML(c *gin.Context, indexHTML []byte) {
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("X-Frame-Options", "DENY")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("Content-Security-Policy", indexHTMLCSP)
	if c.Request.Method == http.MethodHead {
		c.Header("Content-Type", "text/html; charset=utf-8")
		c.Status(http.StatusOK)
		return
	}
	c.Data(http.StatusOK, "text/html; charset=utf-8", indexHTML)
}

func detectAssetContentType(name string, data []byte) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".json":
		return "application/json; charset=utf-8"
	case ".html":
		return "text/html; charset=utf-8"
	case ".woff2":
		return "font/woff2"
	case ".ico":
		return "image/x-icon"
	}
	if ct := mime.TypeByExtension(path.Ext(name)); ct != "" {
		return ct
	}
	return http.DetectContentType(data)
}
