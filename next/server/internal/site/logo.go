package site

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
)

// MaxLogoBytes is the largest logo file.
const MaxLogoBytes = 1 << 20

// multipartSlack is what the request body may hold beyond the file: the
// multipart boundaries and part headers.
const multipartSlack = 64 << 10

// Headers of the logo image. The CSP and nosniff keep an SVG opened on its
// own from running anything; the URL carries the ETag, so it never changes.
const (
	logoCSP       = "default-src 'none'; style-src 'unsafe-inline'; sandbox"
	cacheForever  = "public, max-age=31536000, immutable"
	cacheValidate = "no-cache"
)

// rasterTypes are the accepted types http.DetectContentType reports, each
// with the type the logo is stored and served as.
var rasterTypes = map[string]string{
	"image/png":                "image/png",
	"image/jpeg":               "image/jpeg",
	"image/webp":               "image/webp",
	"image/gif":                "image/gif",
	"image/x-icon":             "image/x-icon",
	"image/vnd.microsoft.icon": "image/x-icon",
}

const svgType = "image/svg+xml"

// logo serves the image. A URL with the current ETag as ?v is cached for
// good; any other is revalidated, so an old ?v never pins the new image.
func (s *Service) logo(c *gin.Context) {
	v, err := s.snap.Get(c.Request.Context())
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	if v.Logo == nil {
		httpapi.Fail(c, core.ErrNotFound.WithMessage("no logo"))
		return
	}
	etag := `"` + v.Logo.ETag + `"`
	h := c.Writer.Header()
	h.Set("ETag", etag)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", logoCSP)
	h.Set("Cache-Control", cacheValidate)
	if c.Query("v") == v.Logo.ETag {
		h.Set("Cache-Control", cacheForever)
	}
	if etagMatches(c.GetHeader("If-None-Match"), etag) {
		c.Status(http.StatusNotModified)
		return
	}
	c.Data(http.StatusOK, v.Logo.ContentType, v.Logo.Data)
}

// etagMatches reports whether an If-None-Match header names etag (weak
// comparison) or is "*".
func etagMatches(header, etag string) bool {
	for t := range strings.SplitSeq(header, ",") {
		t = strings.TrimPrefix(strings.TrimSpace(t), "W/")
		if t == "*" || t == etag {
			return true
		}
	}
	return false
}

// putLogo takes the image in multipart field "file".
func (s *Service) putLogo(c *gin.Context) {
	ctx := c.Request.Context()
	data, err := logoFile(c)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	contentType, err := DetectLogoType(ctx, data)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	logo := newLogo(contentType, data)
	detail := map[string]any{"content_type": contentType, "size": len(data), "etag": logo.ETag}
	s.save(c, "settings.site.logo.update", detail, func(v *Settings) { v.Logo = logo })
}

// logoFile reads multipart field "file", refusing a file (or body) over
// MaxLogoBytes with 413.
func logoFile(c *gin.Context) ([]byte, error) {
	ctx := c.Request.Context()
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, MaxLogoBytes+multipartSlack)
	fh, err := c.FormFile("file")
	if tooLarge := new(http.MaxBytesError); errors.As(err, &tooLarge) {
		return nil, errLogoTooLarge(ctx)
	}
	if err != nil {
		return nil, core.InvalidFields(core.FieldError{Field: "file", Code: "required", Message: core.Text(ctx,
			"multipart field \"file\" is required", "缺少 multipart 字段 \"file\"")})
	}
	if fh.Size > MaxLogoBytes {
		return nil, errLogoTooLarge(ctx)
	}
	f, err := fh.Open()
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxLogoBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxLogoBytes {
		return nil, errLogoTooLarge(ctx)
	}
	return data, nil
}

func errLogoTooLarge(ctx context.Context) error {
	return core.NewError(http.StatusRequestEntityTooLarge, "payload_too_large",
		core.Text(ctx, "the logo is larger than 1 MB (1048576 bytes)", "Logo 超过 1 MB（1048576 字节）"))
}

// DetectLogoType is the type of a logo by its content alone: one of the
// raster types http.DetectContentType recognises, or an SVG that passes
// checkSVG. Anything else is refused with invalid_argument.
func DetectLogoType(ctx context.Context, data []byte) (string, error) {
	if len(data) == 0 {
		return "", invalidFile(ctx, "the file is empty", "文件为空")
	}
	if mt, _, err := mime.ParseMediaType(http.DetectContentType(data)); err == nil {
		if t, ok := rasterTypes[mt]; ok {
			return t, nil
		}
	}
	if !looksLikeXML(data) {
		return "", invalidFile(ctx, "the file must be a PNG, JPEG, WebP, GIF, ICO or SVG image",
			"文件必须是 PNG、JPEG、WebP、GIF、ICO 或 SVG 图片")
	}
	if reason := checkSVG(data); reason != nil {
		return "", invalidFile(ctx, "SVG refused: "+reason.en, "SVG 不被接受："+reason.zh)
	}
	return svgType, nil
}

// looksLikeXML reports whether data starts, after a byte order mark and
// white space, with "<".
func looksLikeXML(data []byte) bool {
	s := strings.TrimLeft(strings.TrimPrefix(string(data[:min(len(data), 512)]), "\xef\xbb\xbf"), " \t\r\n")
	return strings.HasPrefix(s, "<")
}

func invalidFile(ctx context.Context, en, zh string) error {
	return core.InvalidFields(core.FieldError{Field: "file", Code: "invalid", Message: core.Text(ctx, en, zh)})
}
