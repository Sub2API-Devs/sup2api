package canon

import (
	"strconv"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/sdk/platforms"
)

// The image protocol (CONVERT-MATRIX §9.12): OpenAI images, inbound only,
// with an endpoint for generations and one for edits
// (platforms.EndpointImagesEdits). A request is one user message, the
// prompt then the images of an edit (the mask an image part of role
// ImageMask), with Output asking for an image. Only JSON bodies are read
// (a multipart body is refused at the gateway's door, CONTRACTS §121); an
// upstream answering images (Gemini, CapImageOutput) serves them.
//
//   - n other than 1 and response_format other than b64_json cannot be
//     converted (RequestError), as through the Responses image tool.
//   - size, quality, background, output_format, output_compression and
//     partial_images are the options of Output.Image; the members the IR
//     has no field for (user, moderation, style, ...) go as params, lost
//     to a builder that does not take them.

// ProtocolImages is the protocol of the image task.
const ProtocolImages = "openai.images"

// Names of the image options (ImageSpec), for the paths of their losses.
const (
	imageSize          = "size"
	imageAspectRatio   = "aspect_ratio"
	imageQuality       = "quality"
	imageBackground    = "background"
	imageFormat        = "output_format"
	imageCompression   = "output_compression"
	imagePartialImages = "partial_images"
)

// imagePath is where the client gave an option of s: its member, or the
// option's IR path for a request a plugin parsed.
func (s *ImageSpec) imagePath(name string) string {
	if p := s.paths[name]; p != "" {
		return p
	}
	return "output.image." + name
}

// parseImagesRequest reads a request of the endpoint it came to: the
// images and mask only of an edit.
func parseImagesRequest(in ParseInput, l *losses) (*Request, error) {
	return parseOpenAIImages(in, in.EndpointID == platforms.EndpointImagesEdits, l)
}

func parseOpenAIImages(in ParseInput, edit bool, l *losses) (*Request, error) {
	o, err := decodeJObject(in.Body, "request")
	if err != nil {
		return nil, err
	}
	img := &ImageSpec{paths: map[string]string{}}
	c := &Request{Platform: PlatformOpenAI, Output: &OutputSpec{Modalities: []string{"image"}, Image: img}}
	msg := Message{Role: RoleUser, Path: "prompt"}
	var images []Part
	prompt := false
	for _, k := range members(o) {
		v := o[k]
		if v == nil {
			continue
		}
		switch k {
		case "model":
			c.Model, err = jstr(v, k)
		case "prompt":
			var s string
			if s, err = jstr(v, k); err == nil {
				msg.Parts, prompt = append(msg.Parts, textPart(s, k)), true
			}
		case "stream":
			c.Stream, err = jbool(v, k)
		case "n":
			if img.N, err = jint(v, k, 1, 1<<31-1); err == nil && img.N != 1 {
				err = cfail(k, "only one image per request")
			}
		case "response_format":
			if f, _ := v.(string); f != "b64_json" {
				err = cfail(k, "only b64_json")
			}
		case imageSize:
			img.Size, err = jstr(v, k)
		case imageQuality:
			img.Quality, err = jstr(v, k)
		case imageBackground:
			img.Background, err = jstr(v, k)
		case imageFormat:
			img.Format, err = jstr(v, k)
		case imageCompression:
			img.Compression, err = jint(v, k, 0, 100)
		case imagePartialImages:
			img.PartialImages, err = jint(v, k, 0, 1<<31-1)
		case "images", "mask":
			if !edit {
				c.param(k, k, v)
				break
			}
			var parts []Part
			if parts, err = openAIImageRefs(k, v, l); err == nil {
				images = append(images, parts...)
			}
		default:
			c.param(k, k, v)
		}
		if err != nil {
			return nil, err
		}
		img.paths[k] = k
	}
	if !prompt {
		return nil, cfail("prompt", "expected string")
	}
	// The mask follows the images it masks.
	for _, p := range images {
		if p.ImageRole == ImageInput {
			msg.Parts = append(msg.Parts, p)
		}
	}
	for _, p := range images {
		if p.ImageRole == ImageMask {
			msg.Parts = append(msg.Parts, p)
		}
	}
	c.Msgs = []Message{msg}
	return c, nil
}

// openAIImageRefs reads the images of an edit (a list) or its mask (one),
// each an object with image_url (a URL or data URL) or file_id; other
// members are lost.
func openAIImageRefs(k string, v any, l *losses) ([]Part, error) {
	if k == "mask" {
		p, err := openAIImageRef(v, k, l)
		p.ImageRole = ImageMask
		return []Part{p}, err
	}
	list, err := jlist(v, k)
	if err != nil {
		return nil, err
	}
	out := make([]Part, 0, len(list))
	for i, x := range list {
		p, err := openAIImageRef(x, jpos(k, i), l)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func openAIImageRef(v any, path string, l *losses) (Part, error) {
	p := Part{Kind: PartImage, Path: path}
	o, err := jobj(v, path)
	if err != nil {
		return p, err
	}
	for _, k := range members(o) {
		switch k {
		case "image_url":
			p.URL, err = jnonempty(o[k], path+"."+k)
		case "file_id":
			p.FileID, err = jnonempty(o[k], path+"."+k)
		default:
			l.add(LossImage, path+"."+k)
		}
		if err != nil {
			return p, err
		}
	}
	if p.URL == "" && p.FileID == "" {
		return p, cfail(path, "expected image_url or file_id")
	}
	return p, nil
}

// imageDims reads a size of the form <width>x<height>.
func imageDims(size string) (w, h int, ok bool) {
	ws, hs, found := strings.Cut(size, "x")
	if !found {
		return 0, 0, false
	}
	w, err1 := strconv.Atoi(ws)
	h, err2 := strconv.Atoi(hs)
	return w, h, err1 == nil && err2 == nil && w > 0 && h > 0
}
