package gateway

import (
	"mime"
	"unicode/utf8"

	"github.com/tidwall/gjson"
)

// multipartType is the media type an endpoint with request.multipart also
// takes its body in.
const multipartType = "multipart/form-data"

// isMultipart reports whether the request is one the endpoint takes as a
// form (manifest request.multipart): labelled so, with the boundary it is
// read by. The label is handed to plugins, whose strings are UTF-8.
func (c *call) isMultipart() bool {
	if !c.ep.Request.Multipart || len(c.body) == 0 {
		return false
	}
	label := c.c.GetHeader("Content-Type")
	media, params, err := mime.ParseMediaType(label)
	return err == nil && media == multipartType && params["boundary"] != "" && utf8.ValidString(label)
}

// jsonBody is the body for whatever reads JSON fields from it: empty for a
// form, whose bytes (a file's, not even UTF-8) are the plugin's alone.
// gjson would find "fields" in them and hand them on in proto strings.
func (c *call) jsonBody() []byte { return c.jsonOnly(c.body) }

// jsonOnly is jsonBody for body, a form of the request going upstream.
func (c *call) jsonOnly(body []byte) []byte {
	if c.multipartBody {
		return nil
	}
	return body
}

// bodyRoot is the current body parsed as a gjson root, parsed once per body
// version. gjson keeps a document as a string, so parsing copies it (a
// megabyte for a large request), and the model-reference scan runs once per
// declared rule, before hooks and after them. setBody drops it: a scan of the
// new bytes must not see the old document.
func (c *call) bodyRoot() gjson.Result {
	if !c.docValid {
		c.doc, c.docValid = gjson.ParseBytes(c.jsonBody()), true
	}
	return c.doc
}
