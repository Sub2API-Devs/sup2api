package grok

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

// Kind is a data-plane operation.
type Kind string

// The operations of the data plane.
const (
	KindResponses   Kind = "responses"
	KindChat        Kind = "chat"
	KindImages      Kind = "images"
	KindVideos      Kind = "videos"
	KindVideoStatus Kind = "video_status"
	KindTTS         Kind = "tts"
	KindSTT         Kind = "stt"
	KindModels      Kind = "models"
)

// HasSession reports whether calls of k belong to a conversation.
func (k Kind) HasSession() bool { return k == KindResponses || k == KindChat }

// Method returns the HTTP method of k.
func (k Kind) Method() string {
	if k == KindVideoStatus || k == KindModels {
		return http.MethodGet
	}
	return http.MethodPost
}

// Accept returns the accept header the official client sends for k.
func (k Kind) Accept(stream bool) string {
	switch {
	case stream:
		return eventStream
	case k.HasSession():
		return ""
	case k == KindTTS:
		return "application/json, audio/*"
	}
	return jsonType
}

// VideoStatusPath returns the path of a video job.
func VideoStatusPath(id string) string { return "/videos/" + url.PathEscape(id) }

const encryptedReasoning = "reasoning.encrypted_content"

// RewriteBody adds what the official client always sends and a caller may have left out. Everything else keeps its
// bytes. body must be a JSON object for the kinds with a session; other bodies pass through.
func RewriteBody(k Kind, body []byte, stream, cliProxy bool) ([]byte, error) {
	switch {
	case k == KindResponses:
		return jsonedit.Edit(body, func(d *jsonedit.Doc) {
			d.Default("store", []byte("false"))
			if cliProxy {
				includeEncryptedReasoning(d)
			}
		})
	case k == KindChat && stream:
		return jsonedit.Edit(body, func(d *jsonedit.Doc) {
			d.Default("stream_options.include_usage", []byte("true"))
		})
	}
	return body, nil
}

func includeEncryptedReasoning(d *jsonedit.Doc) {
	include := d.Root().Get("include")
	if !include.Exists() || include.Type == gjson.Null {
		d.Set("include", []byte(`["`+encryptedReasoning+`"]`))
		return
	}
	if !include.IsArray() {
		return // the upstream reports the bad type
	}
	items := make([]json.RawMessage, 0, 4)
	for _, item := range include.Array() {
		if item.String() == encryptedReasoning {
			return
		}
		items = append(items, json.RawMessage(item.Raw))
	}
	items = append(items, json.RawMessage(`"`+encryptedReasoning+`"`))
	encoded, _ := json.Marshal(items)
	d.Replace(include, encoded)
}

// ConversationSeed returns the caller's own name for its conversation, or "".
func ConversationSeed(body []byte, header http.Header, fingerprint string) string {
	for _, field := range []string{"prompt_cache_key", "conversation_id", "conversation.id", "conversation"} {
		if v := gjson.GetBytes(body, field); v.Type == gjson.String && strings.TrimSpace(v.Str) != "" {
			return field + ":" + strings.TrimSpace(v.Str)
		}
	}
	for _, name := range []string{"Session-Id", "Session_id", "X-Claude-Code-Session-Id", "X-Grok-Conv-Id"} {
		if v := strings.TrimSpace(header.Get(name)); v != "" {
			return "header:" + v
		}
	}
	if fingerprint = strings.TrimSpace(fingerprint); fingerprint != "" {
		return "fingerprint:" + fingerprint
	}
	return ""
}
