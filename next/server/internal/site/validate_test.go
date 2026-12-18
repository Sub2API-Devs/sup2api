package site

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

func TestNormalizeName(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		in, want string
		code     string
	}{
		{in: "", want: ""},
		{in: "   ", want: ""},
		{in: "  My Site\t", want: "My Site"},
		{in: "站点", want: "站点"},
		{in: strings.Repeat("名", 64), want: strings.Repeat("名", 64)},
		{in: " " + strings.Repeat("a", 64) + " ", want: strings.Repeat("a", 64)},
		{in: strings.Repeat("名", 65), code: "too_long"},
		{in: "a\x00b", code: "invalid"},
		{in: "a\nb", code: "invalid"},
		{in: "a\u0085b", code: "invalid"},
		{in: "a\x7fb", code: "invalid"},
	} {
		got, fe := NormalizeName(ctx, tc.in)
		switch {
		case tc.code != "" && (fe == nil || fe.Code != tc.code || fe.Field != "name"):
			t.Errorf("%q: want %s, got %q %+v", tc.in, tc.code, got, fe)
		case tc.code == "" && (fe != nil || got != tc.want):
			t.Errorf("%q: want %q, got %q %+v", tc.in, tc.want, got, fe)
		}
	}
}

func encoded(t *testing.T, enc func(*bytes.Buffer, image.Image) error) []byte {
	t.Helper()
	img := image.NewPaletted(image.Rect(0, 0, 4, 4), color.Palette{color.Black, color.White})
	var b bytes.Buffer
	if err := enc(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func pngBytes(t *testing.T) []byte {
	return encoded(t, func(b *bytes.Buffer, m image.Image) error { return png.Encode(b, m) })
}

// webpBytes is a minimal lossless WebP header, enough for content sniffing.
var webpBytes = []byte("RIFF\x1a\x00\x00\x00WEBPVP8L\x0d\x00\x00\x00\x2f\x00\x00\x00\x10\x07\x10\x11\x11\x88\x88\xfe\x07\x00")

// icoBytes is an ICO header with one 1x1 entry.
var icoBytes = []byte("\x00\x00\x01\x00\x01\x00\x01\x01\x00\x00\x01\x00\x20\x00\x30\x00\x00\x00\x16\x00\x00\x00")

func TestDetectLogoType(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		data []byte
		want string
	}{
		"png":                                {pngBytes(t), "image/png"},
		"jpeg":                               {encoded(t, func(b *bytes.Buffer, m image.Image) error { return jpeg.Encode(b, m, nil) }), "image/jpeg"},
		"gif":                                {encoded(t, func(b *bytes.Buffer, m image.Image) error { return gif.Encode(b, m, nil) }), "image/gif"},
		"webp":                               {webpBytes, "image/webp"},
		"ico":                                {icoBytes, "image/x-icon"},
		"svg":                                {[]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"><rect width="1" height="1"/></svg>`), "image/svg+xml"},
		"svg with declaration, BOM, comment": {[]byte("\xef\xbb\xbf<?xml version=\"1.0\"?>\n<!-- logo -->\n<svg xmlns=\"http://www.w3.org/2000/svg\"/>"), "image/svg+xml"},
	} {
		got, err := DetectLogoType(ctx, tc.data)
		if err != nil || got != tc.want {
			t.Errorf("%s: got %q, %v; want %q", name, got, err, tc.want)
		}
	}
	for name, data := range map[string][]byte{
		"empty":       {},
		"text":        []byte("hello"),
		"html":        []byte("<html><body>x</body></html>"),
		"pdf":         []byte("%PDF-1.4\n"),
		"bmp":         append([]byte("BM"), make([]byte, 64)...),
		"svg script":  []byte(`<svg><script>alert(1)</script></svg>`),
		"zip":         []byte("PK\x03\x04rest"),
		"broken xml":  []byte(`<svg><g></svg>`),
		"not svg xml": []byte(`<?xml version="1.0"?><note/>`),
	} {
		_, err := DetectLogoType(ctx, data)
		if e := core.AsError(err); err == nil || e.Status != http.StatusBadRequest {
			t.Errorf("%s: want 400, got %v", name, err)
		}
	}
}

func TestCheckSVG(t *testing.T) {
	ok := map[string]string{
		"plain":       `<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"><circle cx="5" cy="5" r="4" fill="red"/></svg>`,
		"fragment":    `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"><defs><path id="p" d="M0 0"/></defs><use xlink:href="#p"/><use href=" #p"/></svg>`,
		"data image":  `<svg xmlns="http://www.w3.org/2000/svg"><image href="data:image/png;base64,iVBORw0KGgo="/></svg>`,
		"style local": `<svg xmlns="http://www.w3.org/2000/svg"><style>.a{fill:url(#g)}</style><rect class="a" style="fill:url('#g')"/></svg>`,
		"doctype":     `<?xml version="1.0"?><!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd"><svg xmlns="http://www.w3.org/2000/svg"/>`,
		"inkscape":    `<svg xmlns="http://www.w3.org/2000/svg" xmlns:sodipodi="http://sodipodi.sourceforge.net/DTD/sodipodi-0.dtd"><sodipodi:namedview id="v"/><text>one</text></svg>`,
		"animation":   `<svg xmlns="http://www.w3.org/2000/svg"><rect><animate attributeName="opacity" from="0" to="1" dur="1s"/></rect></svg>`,
	}
	for name, s := range ok {
		if r := checkSVG([]byte(s)); r != nil {
			t.Errorf("%s: refused: %s", name, r.en)
		}
	}
	refused := map[string]string{
		"script":            `<svg><script>alert(1)</script></svg>`,
		"script ns":         `<svg xmlns:h="http://www.w3.org/1999/xhtml"><h:script>alert(1)</h:script></svg>`,
		"script upper":      `<svg><SCRIPT>alert(1)</SCRIPT></svg>`,
		"onload":            `<svg onload="alert(1)"/>`,
		"onclick nested":    `<svg><g><rect onClick="alert(1)"/></g></svg>`,
		"javascript href":   `<svg><a href="javascript:alert(1)"><rect/></a></svg>`,
		"javascript spaced": `<svg><a xlink:href="java&#x09;script:alert(1)" xmlns:xlink="http://www.w3.org/1999/xlink"><rect/></a></svg>`,
		"javascript values": `<svg><rect><set attributeName="fill" to="javascript:alert(1)"/></rect></svg>`,
		"foreignObject":     `<svg><foreignObject><div xmlns="http://www.w3.org/1999/xhtml">x</div></foreignObject></svg>`,
		"xhtml element":     `<svg><div xmlns="http://www.w3.org/1999/xhtml">x</div></svg>`,
		"iframe":            `<svg><iframe src="x"/></svg>`,
		"external href":     `<svg><image href="https://example.com/x.png"/></svg>`,
		"external xlink":    `<svg xmlns:xlink="http://www.w3.org/1999/xlink"><use xlink:href="other.svg#a"/></svg>`,
		"protocol relative": `<svg><image href="//example.com/x.png"/></svg>`,
		"data html":         `<svg><image href="data:text/html,hi"/></svg>`,
		"animate href":      `<svg><a><set attributeName="xlink:href" to="https://example.com"/></a></svg>`,
		"css url":           `<svg><style>rect{fill:url(https://example.com/a)}</style></svg>`,
		"css import":        `<svg><style>@import "https://example.com/a.css";</style></svg>`,
		"style attr url":    `<svg><rect style="background:url( 'http://example.com/a' )"/></svg>`,
		"stylesheet pi":     `<?xml-stylesheet href="https://example.com/a.css"?><svg/>`,
		"entities":          `<!DOCTYPE svg [<!ENTITY x "y">]><svg>&x;</svg>`,
		"root not svg":      `<html><svg/></html>`,
		"two roots":         `<svg/><svg/>`,
		"no root":           `<?xml version="1.0"?>`,
		"not well-formed":   `<svg><rect></svg>`,
		"unknown entity":    `<svg>&nbsp;</svg>`,
	}
	for name, s := range refused {
		if r := checkSVG([]byte(s)); r == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestETagMatches(t *testing.T) {
	for header, want := range map[string]bool{
		`"abc"`: true, `W/"abc"`: true, `"x", "abc"`: true, `*`: true,
		``: false, `"ab"`: false, `abc`: false,
	} {
		if got := etagMatches(header, `"abc"`); got != want {
			t.Errorf("%q: got %v", header, got)
		}
	}
}
