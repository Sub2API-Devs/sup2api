package bridgetest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/tidwall/gjson"
)

// formatImagesSSE converts a 2xx Codex /backend-api/codex/images/{generations,edits}
// JSON body into OpenAI image_generation.completed / image_edit.completed SSE events
// (matching next/codex-cli/src/server/images_sse.rs).
func formatImagesSSE(decodedJSON []byte, eventName string) ([]byte, error) {
	evType, ok := parseImageStreamEventName(eventName)
	if !ok {
		return nil, fmt.Errorf("unsupported image stream event %q", eventName)
	}
	if !gjson.ValidBytes(decodedJSON) {
		return nil, errors.New("invalid JSON response from Codex images upstream")
	}
	root := gjson.ParseBytes(decodedJSON)
	if !root.IsObject() {
		return nil, errors.New("Codex images response is not a JSON object")
	}
	dataNode := root.Get("data")
	if !dataNode.IsArray() {
		return nil, errors.New("Codex images response missing data array")
	}
	items := dataNode.Array()
	usage := root.Get("usage")
	if len(items) == 0 {
		return formatEmptyImagesErrorSSE(usage), nil
	}
	return formatImagesItemsSSE(root, items, usage, evType), nil
}

func parseImageStreamEventName(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "image_generation.completed":
		return "image_generation.completed", true
	case "image_edit.completed":
		return "image_edit.completed", true
	default:
		return "", false
	}
}

func formatEmptyImagesErrorSSE(usage gjson.Result) []byte {
	payload := map[string]any{
		"type": "error",
		"error": map[string]any{
			"message": "the model finished without an image",
			"type":    "invalid_request_error",
		},
	}
	if usage.IsObject() {
		payload["usage"] = json.RawMessage(usage.Raw)
	}
	b, _ := json.Marshal(payload)
	return []byte("event: error\ndata: " + string(b) + "\n\n")
}

func formatImagesItemsSSE(root gjson.Result, items []gjson.Result, usage gjson.Result, evType string) []byte {
	createdAt := root.Get("created").Int()
	outFormat := strings.TrimSpace(root.Get("output_format").Str)
	if outFormat == "" {
		outFormat = "png"
	}
	bg := strings.TrimSpace(root.Get("background").Str)
	quality := strings.TrimSpace(root.Get("quality").Str)
	size := strings.TrimSpace(root.Get("size").Str)

	var out bytes.Buffer
	lastIdx := len(items) - 1
	for idx, item := range items {
		ev := buildImageSSEEventMap(item, evType, outFormat, bg, quality, size, createdAt, idx == lastIdx, usage)
		line, _ := json.Marshal(ev)
		out.WriteString("event: ")
		out.WriteString(evType)
		out.WriteString("\ndata: ")
		out.Write(line)
		out.WriteString("\n\n")
	}
	return out.Bytes()
}

func buildImageSSEEventMap(
	item gjson.Result,
	evType, outFormat, bg, quality, size string,
	createdAt int64,
	isLast bool,
	usage gjson.Result,
) map[string]any {
	ev := map[string]any{
		"type":          evType,
		"b64_json":      item.Get("b64_json").Str,
		"created_at":    createdAt,
		"output_format": outFormat,
	}
	if bg != "" {
		ev["background"] = bg
	}
	if quality != "" {
		ev["quality"] = quality
	}
	if size != "" {
		ev["size"] = size
	}
	if rp := strings.TrimSpace(item.Get("revised_prompt").Str); rp != "" {
		ev["revised_prompt"] = rp
	}
	if isLast && usage.IsObject() {
		ev["usage"] = json.RawMessage(usage.Raw)
	}
	return ev
}
