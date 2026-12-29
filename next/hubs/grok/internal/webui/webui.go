// Package webui embeds the built admin console (web/ builds into dist/).
package webui

import (
	"embed"

	"github.com/gin-gonic/gin"

	subhubwebui "github.com/Sub2API-Devs/sup2api/next/subhub/webui"
)

//go:embed all:dist
var embeddedDist embed.FS

// RegisterSPA mounts the console onto r.
func RegisterSPA(r *gin.Engine) { subhubwebui.RegisterEmbeddedSPA(r, embeddedDist, "dist") }
