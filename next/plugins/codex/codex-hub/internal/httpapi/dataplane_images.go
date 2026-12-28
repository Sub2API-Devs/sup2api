package httpapi

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	maxMultipartEditImages = 5
	controlReadTimeout     = 30 * time.Second
)

var errPayloadTooLarge = errors.New("request payload exceeds size limit")

func readBoundedRequestBody(c *gin.Context, maxBytes int64) ([]byte, error) {
	if c.Request == nil || c.Request.Body == nil {
		return nil, nil
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBytes)
	defer c.Request.Body.Close()
	return io.ReadAll(c.Request.Body)
}

func readControlBody(c *gin.Context) ([]byte, error) {
	if c != nil && c.Writer != nil {
		rc := http.NewResponseController(c.Writer)
		_ = rc.SetReadDeadline(time.Now().Add(controlReadTimeout))
		defer func() { _ = rc.SetReadDeadline(time.Time{}) }()
	}
	return readBoundedRequestBody(c, maxControlBodyBytes)
}

func (s *Server) readDataplaneBody(c *gin.Context) ([]byte, error) {
	return readBoundedRequestBody(c, s.maxBodyBytes())
}

func (s *Server) readImagesRequestBody(c *gin.Context) ([]byte, error) {
	ct := strings.ToLower(strings.TrimSpace(c.ContentType()))
	if !strings.HasPrefix(ct, "multipart/form-data") {
		return s.readDataplaneBody(c)
	}
	if c.Request == nil || c.Request.Body == nil {
		return nil, errors.New("empty multipart form")
	}
	maxBytes := s.maxBodyBytes()
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBytes)
	err := c.Request.ParseMultipartForm(min(maxBytes, defaultMultipartMemoryBytes))
	if c.Request.MultipartForm != nil {
		defer func() { _ = c.Request.MultipartForm.RemoveAll() }()
	}
	if err != nil {
		if isBodyTooLargeError(err) {
			return nil, errPayloadTooLarge
		}
		return nil, errors.New("invalid multipart form payload")
	}
	return convertMultipartImageEditToJSON(c.Request.MultipartForm, maxBytes)
}

func convertMultipartImageEditToJSON(form *multipart.Form, maxBytes int64) ([]byte, error) {
	if form == nil {
		return nil, errors.New("empty multipart form")
	}
	// Unused mask / mask[] fields are intentionally ignored to match JSON /v1/images/edits behavior.
	payload := make(map[string]any, 10)
	for _, key := range []string{"prompt", "model", "size", "quality", "background", "output_format", "response_format"} {
		if val := firstTrimmedFormValue(form, key); val != "" {
			payload[key] = val
		}
	}
	for _, intKey := range []string{"n", "frame_count", "frame_duration_ms"} {
		if err := copyOptionalIntFormField(form, payload, intKey); err != nil {
			return nil, err
		}
	}
	if vals := form.Value["stream"]; len(vals) > 0 {
		v := strings.TrimSpace(vals[0])
		payload["stream"] = v == "1" || strings.EqualFold(v, "true")
	}

	images, err := encodeMultipartFormImages(form, maxBytes)
	if err != nil {
		return nil, err
	}
	if len(images) > 0 {
		payload["images"] = images
	}
	return json.Marshal(payload)
}

func firstTrimmedFormValue(form *multipart.Form, key string) string {
	vals := form.Value[key]
	if len(vals) == 0 {
		return ""
	}
	return strings.TrimSpace(vals[0])
}

func copyOptionalIntFormField(form *multipart.Form, dst map[string]any, key string) error {
	raw := firstTrimmedFormValue(form, key)
	if raw == "" {
		return nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return errors.New(key + " must be an integer")
	}
	dst[key] = n
	return nil
}

func encodeMultipartFormImages(form *multipart.Form, maxBytes int64) ([]map[string]string, error) {
	var fileHeaders []*multipart.FileHeader
	for _, field := range []string{"image", "image[]", "images", "images[]"} {
		fileHeaders = append(fileHeaders, form.File[field]...)
	}
	if len(fileHeaders) > maxMultipartEditImages {
		return nil, fmt.Errorf("images must contain at most %d items", maxMultipartEditImages)
	}
	images := make([]map[string]string, 0, len(fileHeaders))
	for _, fh := range fileHeaders {
		dataURL, err := fileHeaderToDataURL(fh, maxBytes)
		if err != nil {
			return nil, err
		}
		images = append(images, map[string]string{"image_url": dataURL})
	}
	return images, nil
}

func fileHeaderToDataURL(fh *multipart.FileHeader, maxBytes int64) (string, error) {
	if fh.Size > maxBytes {
		return "", errPayloadTooLarge
	}
	f, err := fh.Open()
	if err != nil {
		return "", errors.New("failed to open uploaded image")
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		if isBodyTooLargeError(err) {
			return "", errPayloadTooLarge
		}
		return "", errors.New("failed to read uploaded image")
	}
	if int64(len(raw)) > maxBytes {
		return "", errPayloadTooLarge
	}
	mimeType := strings.TrimSpace(fh.Header.Get("Content-Type"))
	if mimeType == "" || mimeType == "application/octet-stream" {
		mimeType = http.DetectContentType(raw)
	}
	return "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(raw), nil
}
