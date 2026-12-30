package moderation

import (
	"crypto/sha256"
	"encoding/json"
	"slices"
	"strings"
)

// What one flow run is given: a chunk of the segments of a request.

// chunkPart is one segment in a chunk, for the record detail; seg is the index
// of its request segment.
type chunkPart struct {
	seg  int
	role string
	text string
	img  *Image
}

// chunk is what one flow run moderates: up to input_max_chars of text plus
// the images among it. segs lists the request segments it holds.
type chunk struct {
	in    *Input
	segs  []int
	parts []chunkPart
	runes int
}

// add puts segment i of the request, s, into the chunk.
func (c *chunk) add(i int, s *segment) {
	if s.img == nil {
		if c.runes > 0 {
			c.runes++ // the joining space
		}
		c.runes += s.runes
	}
	c.segs = append(c.segs, i)
	c.parts = append(c.parts, chunkPart{seg: i, role: s.role, text: s.text, img: s.img})
}

// finish builds the chunk's Input.
func (c *chunk) finish() {
	in := &Input{}
	texts := make([]string, 0, len(c.parts))
	for _, p := range c.parts {
		if p.img != nil {
			in.Images = append(in.Images, *p.img)
			in.HasURLImage = in.HasURLImage || p.img.URL != ""
		} else {
			texts = append(texts, p.text)
		}
	}
	in.Text = strings.Join(texts, " ")
	h := sha256.New()
	h.Write([]byte(in.Text))
	for _, img := range in.Images {
		sum := sha256.Sum256([]byte(img.raw()))
		h.Write(sum[:])
	}
	copy(in.Hash[:], h.Sum(nil))
	c.in = in
}

// detach copies the image data of the chunk so a queued job does not keep
// the whole hook request alive.
func (c *chunk) detach() {
	for i := range c.in.Images {
		c.in.Images[i].Data = strings.Clone(c.in.Images[i].Data)
		c.in.Images[i].URL = strings.Clone(c.in.Images[i].URL)
	}
	for i := range c.parts {
		if c.parts[i].img != nil {
			img := *c.parts[i].img
			img.Data, img.URL = strings.Clone(img.Data), strings.Clone(img.URL)
			c.parts[i].img = &img
		}
	}
}

// dropImages removes the images drop reports from the chunk: no auditor of the
// flow takes them. Their segments stay listed (segs).
func (c *chunk) dropImages(drop func(*Image) bool) {
	if len(c.in.Images) == 0 {
		return
	}
	c.parts = slices.DeleteFunc(c.parts, func(p chunkPart) bool { return p.img != nil && drop(p.img) })
	c.finish()
}

func anyImage(*Image) bool { return true }

func urlImage(img *Image) bool { return img.URL != "" }

// size is the bytes the chunk holds.
func (c *chunk) size() int64 {
	n := int64(len(c.in.Text)) * 2 // the text and its parts
	for _, img := range c.in.Images {
		n += int64(len(img.Data) + len(img.URL))
	}
	return n
}

// messages renders the chunk as chat messages (role, text and image_url
// parts, consecutive parts of a role merged): the input_message of a record
// (CONTRACTS §72.9).
func (c *chunk) messages() json.RawMessage {
	type msg struct {
		Role    string `json:"role"`
		Content []any  `json:"content"`
	}
	var out []msg
	for _, p := range c.parts {
		var part any
		if p.img != nil {
			part = map[string]any{"type": "image_url", "image_url": map[string]string{"url": p.img.DataURL()}}
		} else {
			text := p.text
			if p.role != RoleUser {
				text = strings.TrimPrefix(text, "["+p.role+"] ")
			}
			part = map[string]any{"type": "text", "text": text}
		}
		if n := len(out); n > 0 && out[n-1].Role == p.role {
			out[n-1].Content = append(out[n-1].Content, part)
			continue
		}
		out = append(out, msg{Role: p.role, Content: []any{part}})
	}
	b, _ := json.Marshal(out)
	return b
}
