package canon

import (
	"errors"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

// The image protocols to Gemini (req_images.go, req_gemini_image.go,
// write_images.go).

const (
	imgReq  = `{"model": "gpt-image-2", "prompt": "a white dot"}`
	imgPNG  = "iVBORw0KGgo="
	imgDraw = "ZHJhZnQ="
	// gemImage is a Gemini image model's reply: a thought image (a draft),
	// a word, then the image.
	gemImage = `{"candidates":[{"content":{"role":"model","parts":[` +
		`{"inlineData":{"mimeType":"image/png","data":"` + imgDraw + `"},"thought":true},` +
		`{"text":"Here it is."},` +
		`{"inlineData":{"mimeType":"image/png","data":"` + imgPNG + `"}}]},"finishReason":"STOP"}],` +
		`"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":1290,"totalTokenCount":1297},"modelVersion":"gemini-3-pro-image"}`
)

func TestImagesRequestToGemini(t *testing.T) {
	j, _, lost := mustConvert(t, ProtocolImages, pGemini, imgReq, Options{})
	expectJSON(t, j, map[string]string{"contents.0.role": "user", "contents.0.parts.0.text": "a white dot", "contents.0.parts.#": "1",
		"generationConfig.responseModalities": `["IMAGE"]`, "!generationConfig.imageConfig": "", "!model": "", "!prompt": ""})
	expectLosses(t, lost)

	for size, want := range map[string]string{
		"auto":      ``,
		"1024x1024": `{"aspectRatio":"1:1"}`,
		"1536x1024": `{"aspectRatio":"3:2"}`,
		"1024x1536": `{"aspectRatio":"2:3"}`,
		"2048x2048": `{"aspectRatio":"1:1","imageSize":"2K"}`,
		"3840x2160": `{"aspectRatio":"16:9","imageSize":"4K"}`,
	} {
		j, _, lost := mustConvert(t, ProtocolImages, pGemini, `{"prompt": "p", "size": "`+size+`"}`, Options{})
		if got := j.Get("generationConfig.imageConfig").Raw; got != want {
			t.Errorf("size %s: imageConfig %s, want %s", size, got, want)
		}
		expectLosses(t, lost)
	}

	// What Gemini has no setting for is lost; quality auto, an opaque
	// background, PNG and no compression are what it does.
	j, _, lost = mustConvert(t, ProtocolImages, pGemini, `{"prompt": "p", "size": "1792x1024", "quality": "high", "background": "transparent",
		"output_format": "jpeg", "output_compression": 50, "partial_images": 2, "n": 1, "response_format": "b64_json", "stream": true,
		"user": "u", "moderation": "low", "style": "vivid"}`, Options{})
	expectJSON(t, j, map[string]string{"!generationConfig.imageConfig": "", "generationConfig.responseModalities": `["IMAGE"]`})
	expectLosses(t, lost, "image:size", "image:quality", "image:background", "image:output_format", "image:output_compression",
		"image:partial_images", "other:user", "other:moderation", "other:style")
	_, _, lost = mustConvert(t, ProtocolImages, pGemini, `{"prompt": "p", "quality": "auto", "background": "opaque", "output_format": "png", "output_compression": 100}`, Options{})
	expectLosses(t, lost)
}

func TestImagesEditRequestToGemini(t *testing.T) {
	j, _, lost := mustConvert(t, ProtocolImagesEdit, pGemini, `{"prompt": "make it red",
		"images": [{"image_url": "data:image/png;base64,`+imgPNG+`"}, {"file_id": "file_1"}],
		"mask": {"image_url": "data:image/png;base64,bWFzaw=="}}`, Options{})
	expectJSON(t, j, map[string]string{"contents.0.parts.#": "2", "contents.0.parts.0.text": "make it red",
		"contents.0.parts.1.inlineData.data": imgPNG, "contents.0.parts.1.inlineData.mimeType": "image/png"})
	// Gemini cannot read an OpenAI file, and edits without a mask.
	expectLosses(t, lost, "image:images[1]", "image:mask")
	// An images member is no edit's on the generations endpoint.
	_, _, lost = mustConvert(t, ProtocolImages, pGemini, `{"prompt": "p", "images": [{"file_id": "f"}]}`, Options{})
	expectLosses(t, lost, "other:images")
}

func TestImagesRequestsThatCannotConvert(t *testing.T) {
	for body, want := range map[string]string{
		`{"prompt": "p", "n": 2}`:                    "n: only one image per request",
		`{"prompt": "p", "response_format": "url"}`:  "response_format: only b64_json",
		`{"model": "m"}`:                             "prompt",
		`{"prompt": "p", "images": [{"detail": 1}]}`: "images[0]: expected image_url or file_id",
	} {
		from := ProtocolImages
		if strings.Contains(body, "images") {
			from = ProtocolImagesEdit
		}
		if _, _, _, err := canonConvert(t, from, pGemini, body, Options{}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", body, err, want)
		}
	}
	// An image request has no conversation for a chat or Anthropic
	// upstream: the registry pairs it only with an upstream answering
	// images (Needs, Offers).
	in, _ := Builtin(ProtocolImages)
	for _, to := range []string{pChat, pResponses, pAnthropic, pGemini} {
		out, _ := Builtin(to)
		offers := len(out.Offers) > 0 && out.Offers[0] == CapImageOutput
		if want := to == pGemini; offers != want || in.Needs[0] != CapImageOutput {
			t.Errorf("%s offers %v", to, out.Offers)
		}
	}
	if in.Outbound != nil {
		t.Error("openai.images has an outbound side")
	}
}

// The thought image is a draft, not the answer; the text has no place in
// an image reply.
func TestImagesReplyFromGemini(t *testing.T) {
	out, lost, err := defectReply(t, ProtocolImages, pGemini, imgReq, gemImage, false)
	if err != nil {
		t.Fatal(err)
	}
	j := gjson.Parse(out)
	expectJSON(t, j, map[string]string{"data.#": "1", "data.0.b64_json": imgPNG, "output_format": "png",
		"usage.input_tokens": "7", "usage.output_tokens": "1290", "usage.total_tokens": "1297"})
	if strings.Contains(out, imgDraw) {
		t.Errorf("draft in %s", out)
	}
	expectLosses(t, lossStrings(lost), "other:response.candidates[0].content.parts[1]")

	sse := "data: " + gemImage + "\n\n"
	for from, name := range map[string]string{ProtocolImages: "image_generation.completed", ProtocolImagesEdit: "image_edit.completed"} {
		out, _, err := defectReply(t, from, "gemini.stream_generate", imgReq, sse, true)
		if err != nil {
			t.Fatal(err)
		}
		evs := parseSSE([]byte(out))
		if len(evs) != 1 || evs[0].Name != name {
			t.Fatalf("%s: %s", from, out)
		}
		expectJSON(t, gjson.ParseBytes(evs[0].Data), map[string]string{"type": name, "b64_json": imgPNG, "output_format": "png",
			"usage.total_tokens": "1297"})
	}

	// A reply without an image has no data; an upstream error is the
	// image API's error event.
	out, _, err = defectReply(t, ProtocolImages, pGemini, imgReq,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"I cannot draw that."}]},"finishReason":"STOP"}]}`, false)
	if err != nil || gjson.Get(out, "data.#").Int() != 0 || !gjson.Get(out, "data").IsArray() {
		t.Fatalf("%s %v", out, err)
	}
	out, _, _ = defectReply(t, ProtocolImages, "gemini.stream_generate", imgReq,
		`data: {"error":{"code":429,"message":"quota","status":"RESOURCE_EXHAUSTED"}}`+"\n\n", true)
	evs := parseSSE([]byte(out))
	// The error speaks the image API's words (D28, error_body.go).
	if len(evs) != 1 || evs[0].Name != "error" {
		t.Fatalf("%s", out)
	}
	expectJSON(t, gjson.ParseBytes(evs[0].Data), map[string]string{"type": "error", "error.message": "quota",
		"error.type": "rate_limit_error"})
}

// A thought (reasoning text with its signature) is one reasoning loss,
// not also an other loss.
func TestImagesReplyReasoningIsOneLoss(t *testing.T) {
	up := `{"candidates":[{"content":{"role":"model","parts":[{"text":"planning","thought":true,"thoughtSignature":"c2ln"},` +
		`{"inlineData":{"mimeType":"image/png","data":"` + imgPNG + `"}}]},"finishReason":"STOP"}]}`
	_, lost, err := defectReply(t, ProtocolImages, pGemini, imgReq, up, false)
	if err != nil {
		t.Fatal(err)
	}
	expectLosses(t, lossStrings(lost), "reasoning:response.candidates[0].content.parts[0]")
}

// A stream the upstream finished without an image (a safety stop, a
// model that only talked) is an error event, not an empty 200 stream.
func TestImagesStreamWithoutImage(t *testing.T) {
	for name, tc := range map[string]struct{ upstream, code, reason string }{
		"safety": {`{"candidates":[{"finishReason":"IMAGE_SAFETY"}]}`, "moderation_blocked", "IMAGE_SAFETY"},
		"talked": {`{"candidates":[{"content":{"role":"model","parts":[{"text":"I cannot draw that."}]},"finishReason":"STOP"}]}`, "", "STOP"},
	} {
		for from, prefix := range map[string]string{ProtocolImages: "image_generation.", ProtocolImagesEdit: "image_edit."} {
			p, ok := assembled(from, "gemini.stream_generate")
			if !ok {
				t.Fatal("no pair")
			}
			bound, _, err := p.Prepare([]byte(imgReq), Options{Model: "m", Stream: true})
			if err != nil {
				t.Fatal(err)
			}
			out, err := runStream(bound, parseSSE([]byte("data: "+tc.upstream+"\n\n")))
			var se *StreamError
			if !errors.As(err, &se) || se.Retryable || ErrorStatus(&se.UpstreamError) != 400 {
				t.Errorf("%s %s: failure %v", name, from, err)
			}
			evs := parseSSE(out)
			if len(evs) != 1 || evs[0].Name != "error" || strings.Contains(string(out), prefix) {
				t.Fatalf("%s %s: %s", name, from, out)
			}
			e := gjson.ParseBytes(evs[0].Data)
			expectJSON(t, e, map[string]string{"type": "error", "error.type": "invalid_request_error"})
			if e.Get("error.code").String() != tc.code || !strings.Contains(e.Get("error.message").String(), tc.reason) {
				t.Errorf("%s %s: %s", name, from, evs[0].Data)
			}
		}
	}
}

// A Responses client gets the image of a Gemini image model as the
// Responses image tool's item; chat and Anthropic clients have no place
// for it.
func TestGeminiImageForTextClients(t *testing.T) {
	out, lost, err := defectReply(t, pResponses, pGemini, defResponsesReq, gemImage, false)
	if err != nil {
		t.Fatal(err)
	}
	j := gjson.Parse(out)
	expectJSON(t, j, map[string]string{"output.#": "2", "output.0.type": "message", "output.0.content.0.text": "Here it is.",
		"output.1.type": "image_generation_call", "output.1.status": "completed", "output.1.result": imgPNG,
		"output.1.output_format": "png"})
	if !strings.HasPrefix(j.Get("output.1.id").String(), "ig_") || strings.Contains(out, imgDraw) {
		t.Errorf("%s", out)
	}
	expectLosses(t, lossStrings(lost))

	out, _, err = defectReply(t, pResponses, "gemini.stream_generate", defResponsesReq, "data: "+gemImage+"\n\n", true)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, ev := range parseSSE([]byte(out)) {
		if strings.Contains(ev.Name, "image_generation_call") || ev.Name == "response.output_item.done" {
			names = append(names, ev.Name)
		}
		if ev.Name == "response.completed" && gjson.GetBytes(ev.Data, "response.output.1.result").String() != imgPNG {
			t.Errorf("completed: %s", ev.Data)
		}
	}
	want := "response.output_item.done response.image_generation_call.in_progress response.image_generation_call.generating " +
		"response.image_generation_call.completed response.output_item.done"
	if strings.Join(names, " ") != want {
		t.Errorf("events %v", names)
	}

	for _, from := range []string{pChat, pAnthropic} {
		req := map[string]string{pChat: defChatReq, pAnthropic: defAnthropicReq}[from]
		out, lost, err := defectReply(t, from, pGemini, req, gemImage, false)
		if err != nil || strings.Contains(out, imgPNG) || strings.Contains(out, imgDraw) {
			t.Fatalf("%s: %s %v", from, out, err)
		}
		expectLosses(t, lossStrings(lost), "image:response.candidates[0].content.parts[2]")
	}
}
