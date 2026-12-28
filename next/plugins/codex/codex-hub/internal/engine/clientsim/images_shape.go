package clientsim

import (
	"cmp"
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ShapeCodexImageBody validates and shapes an openai.images JSON request into
// codex-rs ImageGenerationRequest or ImageEditRequest JSON.
func ShapeCodexImageBody(rawBody []byte, isEdit bool, modelOverride string) ([]byte, string, string, error) {
	if len(rawBody) == 0 || !gjson.ValidBytes(rawBody) {
		return nil, "", "", status.Error(codes.InvalidArgument, "the request body is not a JSON object")
	}
	root := gjson.ParseBytes(rawBody)
	if !root.IsObject() {
		return nil, "", "", status.Error(codes.InvalidArgument, "the request body is not a JSON object")
	}
	promptRes := root.Get("prompt")
	if promptRes.Type != gjson.String || strings.TrimSpace(promptRes.Str) == "" {
		return nil, "", "", status.Error(codes.InvalidArgument, "prompt must be a non-empty string")
	}
	if rf := root.Get("response_format"); rf.Exists() && rf.Type != gjson.Null {
		if rf.Type != gjson.String || rf.Str != "b64_json" {
			return nil, "", "", status.Error(codes.InvalidArgument, "only response_format b64_json is supported")
		}
	}

	resolvedModel := cmp.Or(strings.TrimSpace(modelOverride), strings.TrimSpace(root.Get("model").Str), DefaultImageModel)
	base, err := parseCommonImageWire(root, promptRes.Str, resolvedModel)
	if err != nil {
		return nil, "", "", err
	}
	if !isEdit {
		out, merr := json.Marshal(base)
		return out, resolvedModel, "", merr
	}

	refs, err := parseEditImageReferences(root)
	if err != nil {
		return nil, "", "", err
	}
	out, merr := json.Marshal(codexImageEditWire{
		Images:            refs,
		codexImageGenWire: base,
	})
	return out, resolvedModel, "referenced_image_paths", merr
}

func parseCommonImageWire(root gjson.Result, prompt, model string) (codexImageGenWire, error) {
	w := codexImageGenWire{
		Prompt:     prompt,
		Background: "opaque",
		Model:      model,
		Quality:    "auto",
		Size:       "auto",
	}
	if nRes := root.Get("n"); nRes.Exists() && nRes.Type != gjson.Null {
		if nRes.Type != gjson.Number || nRes.Int() < 1 || float64(nRes.Int()) != nRes.Float() {
			return w, status.Error(codes.InvalidArgument, "n must be a positive integer")
		}
		v := uint64(nRes.Int())
		w.N = &v
	}
	if bg := strings.ToLower(strings.TrimSpace(root.Get("background").Str)); bg != "" {
		switch bg {
		case "transparent", "opaque", "auto":
			w.Background = bg
		}
	}
	if q := strings.ToLower(strings.TrimSpace(root.Get("quality").Str)); q != "" {
		switch q {
		case "low", "medium", "high", "auto":
			w.Quality = q
		}
	}
	if sz := strings.TrimSpace(root.Get("size").Str); sz != "" {
		if strings.EqualFold(sz, "auto") {
			w.Size = "auto"
		} else {
			w.Size = sz
		}
	}
	if strings.EqualFold(strings.TrimSpace(root.Get("output_format").Str), "gif") {
		w.OutputFormat = "gif"
		if fc := root.Get("frame_count"); fc.Type == gjson.Number && fc.Int() >= 2 && fc.Int() <= 16 {
			v := uint32(fc.Int())
			w.FrameCount = &v
		}
		if fd := root.Get("frame_duration_ms"); fd.Type == gjson.Number && fd.Int() >= 20 && fd.Int() <= 2000 {
			v := uint32(fd.Int())
			w.FrameDurationMs = &v
		}
	}
	return w, nil
}

func parseEditImageReferences(root gjson.Result) ([]codexImageRef, error) {
	items, err := collectEditImageRefNodes(root)
	if err != nil {
		return nil, err
	}
	refs := make([]codexImageRef, 0, len(items))
	for _, it := range items {
		ref, rerr := parseSingleEditImageRef(it)
		if rerr != nil {
			return nil, rerr
		}
		refs = append(refs, ref)
	}
	if len(refs) == 0 {
		return nil, status.Error(codes.InvalidArgument, "images_edits requires at least one image reference")
	}
	if len(refs) > MaxEditImages {
		return nil, status.Errorf(codes.InvalidArgument, "images must contain at most %d items", MaxEditImages)
	}
	return refs, nil
}

func collectEditImageRefNodes(root gjson.Result) ([]gjson.Result, error) {
	if imgs := root.Get("images"); imgs.Exists() && imgs.Type != gjson.Null {
		if !imgs.IsArray() {
			return nil, status.Error(codes.InvalidArgument, "images must be an array")
		}
		return imgs.Array(), nil
	}
	single := root.Get("image")
	if !single.Exists() || single.Type == gjson.Null {
		return nil, nil
	}
	if single.IsArray() {
		return single.Array(), nil
	}
	return []gjson.Result{single}, nil
}

func parseSingleEditImageRef(it gjson.Result) (codexImageRef, error) {
	if it.Type == gjson.String && strings.TrimSpace(it.Str) != "" {
		return codexImageRef{ImageURL: strings.TrimSpace(it.Str)}, nil
	}
	if !it.IsObject() {
		return codexImageRef{}, status.Error(codes.InvalidArgument, "invalid image reference in images")
	}
	u := strings.TrimSpace(it.Get("image_url").Str)
	f := strings.TrimSpace(it.Get("file_id").Str)
	if (u == "" && f == "") || (u != "" && f != "") {
		return codexImageRef{}, status.Error(codes.InvalidArgument, "each image reference must specify image_url or file_id")
	}
	return codexImageRef{ImageURL: u, FileID: f}, nil
}
