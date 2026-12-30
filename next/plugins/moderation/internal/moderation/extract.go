package moderation

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/tidwall/gjson"
)

// Hook fields (manifest hooks[].needs, gjson queries evaluated by the core).
// Each is a whole top-level value of the request body (CONTRACTS §72.4,
// 0.6.0). The "|@this" form makes them queries, which the core hands over
// read-only: the grant never lets the plugin patch the body.
const (
	FieldModel              = "model"
	FieldSystem             = "system|@this"
	FieldMessages           = "messages|@this"
	FieldTools              = "tools|@this"
	FieldInput              = "input|@this"
	FieldInstructions       = "instructions|@this"
	FieldContents           = "contents|@this"
	FieldSystemInstruction  = "systemInstruction|@this"
	FieldSystemInstruction2 = "system_instruction|@this"
	FieldPrompt             = "prompt|@this"
	FieldImages             = "images|@this"
)

// HookFields are the needs of the moderation hook, in manifest order.
var HookFields = []string{
	FieldModel, FieldSystem, FieldMessages, FieldTools, FieldInput, FieldInstructions,
	FieldContents, FieldSystemInstruction, FieldSystemInstruction2, FieldPrompt, FieldImages,
}

// Hook ids (manifest hooks[].id).
const (
	HookModeration = "moderation"
	// HookAttempt (gateway.attempt) moderates the requests whose flow
	// depends on the account, with the flow of each attempt's account
	// (CONTRACTS §72.17).
	HookAttempt = "moderation_attempt"
)

// Message formats of a saved input_message (record detail).
const (
	FormatMessages = "messages" // Anthropic messages, OpenAI chat (and every record since 0.6.0)
	FormatGemini   = "gemini"
)

// Roles of the moderated pieces. Every piece except a user one is labelled
// "[role] " in the text the auditors see.
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleSystem    = "system"
	RoleDeveloper = "developer"
	RoleTool      = "tool"     // tool results
	RoleTools     = "tools"    // tool definitions
	RoleDocument  = "document" // documents and text files
)

// Image is one image of the request. Data is base64 without a data: prefix;
// URL is set for images the client sent by reference (never downloaded).
type Image struct {
	MediaType string
	Data      string
	URL       string
}

func (img Image) raw() string {
	if img.URL != "" {
		return img.URL
	}
	return img.Data
}

// DataURL is the image as an OpenAI image_url (the URL itself for URL images).
func (img Image) DataURL() string {
	if img.URL != "" {
		return img.URL
	}
	return "data:" + img.MediaType + ";base64," + img.Data
}

// Input is what one flow run moderates: the text and images of one chunk
// (CONTRACTS §72.4).
type Input struct {
	Text   string
	Images []Image
	// Hash = sha256(text ‖ sha256 of every image), the singleflight key part.
	Hash        [32]byte
	HasURLImage bool
}

// Empty reports whether there is nothing to moderate.
func (in *Input) Empty() bool { return in == nil || (in.Text == "" && len(in.Images) == 0) }

// ---------------------------------------------------------------- pieces

// piece is one text or image of the request, before normalization.
type piece struct {
	role string
	text string
	img  Image
}

// extractor collects the pieces of one request in request order.
type extractor struct {
	pieces []piece
}

func (e *extractor) text(role, s string) {
	if strings.TrimSpace(s) != "" {
		e.pieces = append(e.pieces, piece{role: role, text: s})
	}
}

func (e *extractor) image(role string, img Image) {
	if img.raw() != "" {
		e.pieces = append(e.pieces, piece{role: role, img: img})
	}
}

// arr returns the items of a JSON array (nothing for any other value).
func arr(r gjson.Result) []gjson.Result {
	if !r.IsArray() {
		return nil
	}
	return r.Array()
}

// roleOf maps a message role; the legacy "function" role is a tool result.
func roleOf(role string) string {
	switch role {
	case "", RoleUser:
		return RoleUser
	case "function":
		return RoleTool
	}
	return role
}

func geminiRole(role string) string {
	switch role {
	case "", RoleUser:
		return RoleUser
	case "model":
		return RoleAssistant
	case "function":
		return RoleTool
	}
	return role
}

// content reads a message content: a string, or an array of blocks
// (Anthropic, OpenAI chat and Responses parts).
// Thinking and reasoning blocks are skipped: Anthropic and OpenAI only take
// back the ones they signed or encrypted.
func (e *extractor) content(role string, c gjson.Result) {
	if c.Type == gjson.String {
		e.text(role, c.Str)
		return
	}
	for _, b := range arr(c) {
		if b.Type == gjson.String {
			e.text(role, b.Str)
			continue
		}
		switch b.Get("type").String() {
		case "text", "input_text", "output_text":
			e.text(role, b.Get("text").String())
		case "refusal":
			e.text(role, b.Get("refusal").String())
		case "image":
			src := b.Get("source")
			switch src.Get("type").String() {
			case "url":
				e.image(role, Image{URL: src.Get("url").String()})
			case "base64":
				e.image(role, Image{MediaType: src.Get("media_type").String(), Data: src.Get("data").String()})
			}
		case "image_url", "input_image":
			// chat: image_url:{url}; responses: image_url:"..."
			u := b.Get("image_url")
			if u.IsObject() {
				u = u.Get("url")
			}
			e.image(role, imageFromURL(u.String()))
		case "tool_result":
			e.content(RoleTool, b.Get("content"))
		case "tool_use", "server_tool_use":
			e.jsonText(RoleAssistant, b.Get("input"))
		case "document":
			e.document(b)
		case "search_result":
			e.text(RoleDocument, b.Get("title").String())
			e.content(RoleDocument, b.Get("content"))
		case "input_file":
			e.file(b.Get("file_data").String())
		case "file":
			e.file(b.Get("file.file_data").String())
		}
	}
}

// document reads an Anthropic document block: plain text, content blocks or
// a text file; a PDF is not read (CONTRACTS §72.4 remaining limits).
func (e *extractor) document(b gjson.Result) {
	e.text(RoleDocument, b.Get("title").String())
	e.text(RoleDocument, b.Get("context").String())
	src := b.Get("source")
	switch src.Get("type").String() {
	case "text":
		e.text(RoleDocument, src.Get("data").String())
	case "content":
		e.content(RoleDocument, src.Get("content"))
	case "base64":
		e.text(RoleDocument, decodeText(src.Get("media_type").String(), src.Get("data").String()))
	}
}

// file reads a data: URL file (Responses input_file, chat file): text files
// only.
func (e *extractor) file(dataURL string) {
	rest, ok := strings.CutPrefix(dataURL, "data:")
	if !ok {
		return
	}
	meta, data, found := strings.Cut(rest, ",")
	if !found || !strings.HasSuffix(meta, ";base64") {
		return
	}
	e.text(RoleDocument, decodeText(strings.TrimSuffix(meta, ";base64"), data))
}

// maxDecodedText caps a decoded text file.
const maxDecodedText = 4 << 20

// decodeText decodes base64 text files (text/*, JSON, XML, YAML); "" for
// anything else.
func decodeText(mime, b64 string) string {
	mime = strings.ToLower(strings.TrimSpace(mime))
	if i := strings.IndexByte(mime, ';'); i >= 0 {
		mime = mime[:i]
	}
	textual := strings.HasPrefix(mime, "text/") || mime == "application/json" || mime == "application/xml" ||
		mime == "application/x-yaml" || mime == "application/yaml" || strings.HasSuffix(mime, "+json") || strings.HasSuffix(mime, "+xml")
	if !textual || b64 == "" {
		return ""
	}
	if len(b64) > base64.StdEncoding.EncodedLen(maxDecodedText) {
		b64 = b64[:base64.StdEncoding.EncodedLen(maxDecodedText)]
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return ""
	}
	return string(raw)
}

// responsesInput reads Responses input or instructions: a string, or items.
func (e *extractor) responsesInput(role string, r gjson.Result) {
	if r.Type == gjson.String {
		e.text(role, r.Str)
		return
	}
	for _, it := range arr(r) {
		switch typ := it.Get("type").String(); typ {
		case "", "message":
			e.content(roleOf(it.Get("role").String()), it.Get("content"))
		case "function_call", "mcp_call":
			e.jsonText(RoleAssistant, it.Get("arguments"))
			if typ == "mcp_call" {
				e.jsonText(RoleTool, it.Get("output"))
			}
		case "custom_tool_call":
			e.text(RoleAssistant, it.Get("input").String())
		case "function_call_output", "custom_tool_call_output":
			out := it.Get("output")
			if out.IsArray() {
				e.content(RoleTool, out)
			} else {
				e.jsonText(RoleTool, out)
			}
		}
	}
}

// geminiParts reads {parts:[{text}|{inlineData}|{fileData}|{functionCall}|
// {functionResponse}|...]}.
func (e *extractor) geminiParts(role string, parts gjson.Result) {
	pick := func(p gjson.Result, a, b string) gjson.Result {
		if v := p.Get(a); v.Exists() {
			return v
		}
		return p.Get(b)
	}
	for _, p := range arr(parts) {
		e.text(role, p.Get("text").String())
		if d := pick(p, "inlineData", "inline_data"); d.Exists() {
			mt := pick(d, "mimeType", "mime_type").String()
			if strings.HasPrefix(mt, "image/") {
				e.image(role, Image{MediaType: mt, Data: d.Get("data").String()})
			} else {
				e.text(RoleDocument, decodeText(mt, d.Get("data").String()))
			}
		}
		if f := pick(p, "fileData", "file_data"); f.Exists() {
			mt, uri := pick(f, "mimeType", "mime_type").String(), pick(f, "fileUri", "file_uri").String()
			if strings.HasPrefix(mt, "image/") && uri != "" {
				e.image(role, Image{MediaType: mt, URL: uri})
			}
		}
		e.jsonText(RoleAssistant, pick(p, "functionCall", "function_call").Get("args"))
		e.jsonText(RoleTool, pick(p, "functionResponse", "function_response").Get("response"))
		e.text(RoleAssistant, pick(p, "executableCode", "executable_code").Get("code").String())
		e.text(RoleTool, pick(p, "codeExecutionResult", "code_execution_result").Get("output").String())
	}
}

// jsonText adds the string values of a JSON value (tool call arguments, tool
// outputs): a string holding JSON is read as JSON.
func (e *extractor) jsonText(role string, r gjson.Result) {
	if !r.Exists() {
		return
	}
	var parts []string
	jsonStrings(r, &parts, 0)
	e.text(role, strings.Join(parts, " "))
}

func jsonStrings(r gjson.Result, out *[]string, depth int) {
	if depth > 32 {
		return
	}
	switch {
	case r.Type == gjson.String:
		s := strings.TrimSpace(r.Str)
		if (strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[")) && gjson.Valid(s) {
			jsonStrings(gjson.Parse(s), out, depth+1)
			return
		}
		*out = append(*out, r.Str)
	case r.IsObject() || r.IsArray():
		r.ForEach(func(_, v gjson.Result) bool {
			jsonStrings(v, out, depth+1)
			return true
		})
	}
}

// schemaKeywords are JSON Schema keys whose string values are not text
// ("type": "object").
var schemaKeywords = map[string]bool{"type": true, "$schema": true, "$ref": true, "$id": true, "format": true}

// tools adds one piece per tool definition: its names, descriptions, enum
// values and property names (an instruction can hide in any of them).
func (e *extractor) tools(r gjson.Result) {
	for _, t := range arr(r) {
		var parts []string
		schemaText(t, &parts, 0)
		e.text(RoleTools, strings.Join(parts, " "))
	}
}

func schemaText(r gjson.Result, out *[]string, depth int) {
	if depth > 32 {
		return
	}
	switch {
	case r.IsObject():
		r.ForEach(func(k, v gjson.Result) bool {
			if v.Type == gjson.String {
				if !schemaKeywords[k.Str] {
					*out = append(*out, v.Str)
				}
				return true
			}
			if k.Str == "properties" && v.IsObject() {
				v.ForEach(func(name, _ gjson.Result) bool {
					*out = append(*out, name.Str)
					return true
				})
			}
			schemaText(v, out, depth+1)
			return true
		})
	case r.IsArray():
		r.ForEach(func(_, v gjson.Result) bool {
			if v.Type == gjson.String {
				*out = append(*out, v.Str)
			} else {
				schemaText(v, out, depth+1)
			}
			return true
		})
	}
}

// imageFromURL splits a data URL; anything else is a URL image.
func imageFromURL(u string) Image {
	if rest, ok := strings.CutPrefix(u, "data:"); ok {
		meta, data, found := strings.Cut(rest, ",")
		if found && strings.HasSuffix(meta, ";base64") {
			return Image{MediaType: strings.TrimSuffix(meta, ";base64"), Data: data}
		}
		return Image{}
	}
	return Image{URL: u}
}

// ---------------------------------------------------------------- text

// invisible are the format characters removed from moderated text: zero
// width spaces and joiners, the word joiner and the BOM, which can split a
// word without showing.
func invisible(r rune) bool {
	switch r {
	case 0x200B, 0x200C, 0x200D, 0x2060, 0xFEFF, 0x00AD:
		return true
	}
	return unicode.IsControl(r) && !unicode.IsSpace(r) // NUL and the other control characters
}

// normalizeText joins the parts with spaces, collapses every whitespace run
// into one space, drops NUL, other control characters and zero-width
// characters, turns invalid UTF-8 into U+FFFD and keeps the first limit
// runes (limit <= 0 keeps all). The result is always storable in a
// PostgreSQL text column.
func normalizeText(parts []string, limit int) string {
	var sb strings.Builder
	n, pending := 0, false
	for _, part := range parts {
		pending = pending || n > 0
		for _, r := range part {
			if unicode.IsSpace(r) {
				pending = n > 0
				continue
			}
			if invisible(r) {
				continue
			}
			if limit > 0 && n >= limit {
				return sb.String()
			}
			if pending {
				sb.WriteByte(' ')
				n, pending = n+1, false
				if limit > 0 && n >= limit {
					return sb.String()
				}
			}
			sb.WriteRune(r)
			n++
		}
	}
	return sb.String()
}

// pgText makes s storable in a PostgreSQL text column: no NUL, valid UTF-8.
func pgText(s string) string {
	if strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(s, "\x00", "")
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, string(utf8.RuneError))
	}
	return s
}

// pgJSON makes a JSON document storable in a jsonb column, which rejects
// the \u0000 escape and invalid UTF-8: the strings are cleaned and the
// document encoded again. Documents without either are returned as they are.
func pgJSON(b []byte) []byte {
	if !bytes.Contains(b, []byte(`\u0000`)) && utf8.Valid(b) {
		return b
	}
	var v any
	if json.Unmarshal(bytes.ToValidUTF8(b, []byte(string(utf8.RuneError))), &v) != nil {
		return b
	}
	out, err := json.Marshal(cleanJSON(v))
	if err != nil {
		return b
	}
	return out
}

func cleanJSON(v any) any {
	switch t := v.(type) {
	case string:
		return pgText(t)
	case []any:
		for i := range t {
			t[i] = cleanJSON(t[i])
		}
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[pgText(k)] = cleanJSON(x)
		}
		return out
	}
	return v
}

// visibleChars counts the non-whitespace runes of s.
func visibleChars(s string) int {
	n := 0
	for _, r := range s {
		if !unicode.IsSpace(r) {
			n++
		}
	}
	return n
}

// sampled decides deterministically (by input hash) whether to moderate at
// rate percent (0–100, two decimals).
func sampled(h [32]byte, rate float64) bool {
	if rate >= 100 {
		return true
	}
	return float64(binary.BigEndian.Uint64(h[:8])%10000) < rate*100
}

// fieldString decodes a JSON string hook field ("" when absent or not a
// string).
func fieldString(raw string) string {
	if strings.HasPrefix(raw, `"`) {
		var s string
		if json.Unmarshal([]byte(raw), &s) == nil {
			return s
		}
	}
	return ""
}

// truncateRunes keeps the first n runes of s.
func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n])
}

type contentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func trimJSON(b []byte) []byte { return bytes.TrimLeft(b, " \n\r\t") }
