package grok

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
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
	KindBilling     Kind = "billing" // the Hub's own usage queries
)

// HasSession reports whether calls of k are turns of a conversation.
func (k Kind) HasSession() bool { return k == KindResponses || k == KindChat }

// IsMedia reports whether k makes or reads images, videos or speech.
func (k Kind) IsMedia() bool {
	switch k {
	case KindImages, KindVideos, KindVideoStatus, KindTTS, KindSTT:
		return true
	}
	return false
}

// Method returns the HTTP method of k.
func (k Kind) Method() string {
	if k == KindVideoStatus || k == KindModels || k == KindBilling {
		return http.MethodGet
	}
	return http.MethodPost
}

// Accept returns the accept header the official client sends for k.
func (k Kind) Accept(stream bool) string {
	switch {
	case stream:
		return eventStream
	case k == KindTTS:
		return "application/json, audio/*"
	}
	return anyType
}

// VideoStatusPath returns the path of a video job.
func VideoStatusPath(id string) string { return "/videos/" + url.PathEscape(id) }

const (
	encryptedReasoning = "reasoning.encrypted_content"
	noInlineCitations  = "no_inline_citations"
	// backendSearchModels is the prefix of the models that search on xAI's side (default_models.json of 1.0.45).
	backendSearchModels = "grok-4.6"
)

// foreignFields are top-level fields other clients and the protocol converters send and the official client never does.
var foreignFields = []string{
	"user", "service_tier", "metadata", "safety_identifier", "prompt_cache_retention", "prompt_cache_options", "moderation",
}

// Rewrite is what RewriteBody needs to know about a call.
type Rewrite struct {
	Stream         bool
	CLIProxy       bool // the call goes to the CLI's own backend
	Model          string
	ConversationID string // the x-grok-conv-id of the call
}

// RewriteBody makes a body look like one of the official client: it adds what that always sends and, for the CLI's own
// backend, removes what it never does. Everything else keeps its bytes. body must be a JSON object for the kinds with a
// session; other bodies pass through.
func RewriteBody(k Kind, body []byte, r Rewrite) ([]byte, error) {
	switch k {
	case KindResponses:
		return jsonedit.Edit(body, func(d *jsonedit.Doc) { r.responses(d) })
	case KindChat:
		return jsonedit.Edit(body, func(d *jsonedit.Doc) { r.chat(d) })
	}
	return body, nil
}

func (r Rewrite) responses(d *jsonedit.Doc) {
	r.dropForeign(d)
	d.Default("store", []byte("false"))
	if r.ConversationID != "" {
		d.Set("prompt_cache_key", []byte(strconv.Quote(r.ConversationID)))
	}
	wanted := []string{encryptedReasoning}
	if strings.HasPrefix(strings.ToLower(r.Model), backendSearchModels) {
		wanted = append(wanted, noInlineCitations)
	}
	include(d, wanted)
}

func (r Rewrite) chat(d *jsonedit.Doc) {
	r.dropForeign(d)
	if r.CLIProxy {
		d.Delete("prompt_cache_key")
	}
	if r.Stream {
		d.Default("stream_options.include_usage", []byte("true"))
	}
}

func (r Rewrite) dropForeign(d *jsonedit.Doc) {
	if !r.CLIProxy {
		return
	}
	for _, field := range foreignFields {
		d.Delete(field)
	}
}

// include adds the missing ones of wanted to the include list.
func include(d *jsonedit.Doc, wanted []string) {
	given := d.Root().Get("include")
	if given.Exists() && given.Type != gjson.Null && !given.IsArray() {
		return // the upstream reports the bad type
	}
	items := make([]json.RawMessage, 0, 4)
	for _, item := range given.Array() {
		items = append(items, json.RawMessage(item.Raw))
		wanted = slices.DeleteFunc(wanted, func(w string) bool { return w == item.String() })
	}
	if len(wanted) == 0 {
		return
	}
	for _, w := range wanted {
		items = append(items, json.RawMessage(strconv.Quote(w)))
	}
	encoded, _ := json.Marshal(items)
	d.Set("include", encoded)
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
