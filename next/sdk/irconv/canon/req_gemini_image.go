package canon

import (
	"slices"
	"strconv"
	"strings"
)

// Image output to Gemini (CONVERT-MATRIX §9.12): Output's modalities become
// responseModalities, its image options generationConfig.imageConfig as
// the Gemini API documents it (ai.google.dev/api/generate-content,
// ImageConfig: aspectRatio, imageSize).

// geminiAspectRatios are the aspect ratios imageConfig takes.
var geminiAspectRatios = []string{"1:1", "1:4", "4:1", "1:8", "8:1", "2:3", "3:2", "3:4", "4:3", "4:5", "5:4", "9:16", "16:9", "21:9"}

// geminiImageSizes are the image sizes imageConfig takes beyond its
// default (1K), by the longest edge they serve: a size up to 1536 pixels
// (OpenAI's own sizes) leaves the default, which every Gemini image model
// takes; larger ones ask for 2K or 4K.
var geminiImageSizes = []struct {
	edge int
	size string
}{{1536, ""}, {2560, "2K"}, {1 << 30, "4K"}}

// geminiImageFormats are the output formats a Gemini image is in.
var geminiImageFormats = []string{"png"}

// output writes the output modalities and the image options of the
// request. An image option Gemini has no setting for is an image loss;
// more than one image cannot be converted.
func (b *geminiBuilder) output(gc jobject) error {
	o := b.c.Output
	if o == nil {
		return nil
	}
	if len(o.Modalities) > 0 {
		mods := make([]any, len(o.Modalities))
		for i, m := range o.Modalities {
			mods[i] = strings.ToUpper(m)
		}
		gc["responseModalities"] = mods
	}
	img := o.Image
	if img == nil {
		return nil
	}
	if img.N > 1 {
		return cfail(img.imagePath("n"), "only one image per request")
	}
	ic := jobject{}
	ratio := img.AspectRatio
	if ratio != "" && !slices.Contains(geminiAspectRatios, ratio) {
		b.l.add(LossImage, img.imagePath(imageAspectRatio))
		ratio = ""
	}
	if s := img.Size; s != "" && s != "auto" {
		w, h, ok := imageDims(s)
		r := ""
		if ok {
			g := gcd(w, h)
			r = strconv.Itoa(w/g) + ":" + strconv.Itoa(h/g)
		}
		switch {
		case !ok || !slices.Contains(geminiAspectRatios, r) || ratio != "" && r != ratio:
			b.l.add(LossImage, img.imagePath(imageSize))
		default:
			ratio = r
			for _, z := range geminiImageSizes {
				if max(w, h) <= z.edge {
					if z.size != "" {
						ic["imageSize"] = z.size
					}
					break
				}
			}
		}
	}
	if ratio != "" {
		ic["aspectRatio"] = ratio
	}
	if len(ic) > 0 {
		gc["imageConfig"] = ic
	}
	switch q := img.Quality; q {
	case "", "auto":
	default:
		b.l.add(LossImage, img.imagePath(imageQuality))
	}
	switch bg := img.Background; bg {
	case "", "auto", "opaque":
	default:
		b.l.add(LossImage, img.imagePath(imageBackground))
	}
	if f := img.Format; f != "" && !slices.Contains(geminiImageFormats, f) {
		b.l.add(LossImage, img.imagePath(imageFormat))
	}
	// Uncompressed (100) is what a Gemini PNG is.
	if img.Compression > 0 && img.Compression < 100 {
		b.l.add(LossImage, img.imagePath(imageCompression))
	}
	if img.PartialImages > 0 {
		b.l.add(LossImage, img.imagePath(imagePartialImages))
	}
	return nil
}

func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}
