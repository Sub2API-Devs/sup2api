package site

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"regexp"
	"strings"
)

// svgReason is why an SVG is refused, in both languages.
type svgReason struct{ en, zh string }

func refuse(en, zh string) *svgReason { return &svgReason{en, zh} }

// Element names refused anywhere in an SVG (lower case): scripts, foreign
// content and the elements that embed documents or listen for events.
var refusedElements = map[string]bool{
	"script": true, "foreignobject": true, "iframe": true, "embed": true,
	"object": true, "handler": true, "listener": true,
}

const xhtmlNS = "http://www.w3.org/1999/xhtml"

// cssURL finds the targets of url() in CSS.
var cssURL = regexp.MustCompile(`(?i)url\(\s*['"]?\s*([^'")\s]*)`)

// checkSVG checks an SVG logo and returns why it is refused, nil when it is
// accepted. The file must be well-formed XML whose single root element is
// svg, with no script, foreignObject or embedding element, no XHTML
// element, no on* event attribute, no javascript: link, no processing
// instruction other than the XML declaration, no DOCTYPE with an internal
// subset (entities), and no reference outside the file: href and
// xlink:href start with "#" or "data:image/", CSS url() likewise, and no
// @import. Nothing is rewritten: a file that breaks a rule is refused.
func checkSVG(data []byte) *svgReason {
	d := xml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))))
	d.Strict = true
	depth, roots := 0, 0
	inStyle := false
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return refuse("not well-formed XML: "+err.Error(), "不是格式正确的 XML："+err.Error())
		}
		var r *svgReason
		switch t := tok.(type) {
		case xml.StartElement:
			if depth == 0 {
				roots++
				if roots > 1 || t.Name.Local != "svg" {
					return refuse("the root element must be svg", "根元素必须是 svg")
				}
			}
			depth++
			inStyle = strings.EqualFold(t.Name.Local, "style")
			r = checkElement(t)
		case xml.EndElement:
			depth--
			inStyle = false
		case xml.CharData:
			if inStyle {
				r = checkCSS(string(t))
			}
		case xml.ProcInst:
			if t.Target != "xml" {
				r = refuse("processing instructions are not allowed", "不允许处理指令")
			}
		case xml.Directive:
			if bytes.ContainsAny(t, "[") || bytes.Contains(bytes.ToUpper(t), []byte("ENTITY")) {
				r = refuse("DOCTYPE with entities is not allowed", "不允许带实体声明的 DOCTYPE")
			}
		}
		if r != nil {
			return r
		}
	}
	if roots == 0 {
		return refuse("the root element must be svg", "根元素必须是 svg")
	}
	return nil
}

// checkElement checks an element's name and attributes.
func checkElement(t xml.StartElement) *svgReason {
	name := strings.ToLower(t.Name.Local)
	if refusedElements[name] {
		return refuse("<"+t.Name.Local+"> is not allowed", "不允许 <"+t.Name.Local+"> 元素")
	}
	if t.Name.Space == xhtmlNS {
		return refuse("HTML elements are not allowed", "不允许 HTML 元素")
	}
	animation := name == "set" || strings.HasPrefix(name, "animate")
	for _, a := range t.Attr {
		if r := checkAttr(a, animation); r != nil {
			return r
		}
	}
	return nil
}

// checkAttr checks one attribute; animation tells whether its element is
// an animation, which must not animate a link.
func checkAttr(a xml.Attr, animation bool) *svgReason {
	name := strings.ToLower(a.Name.Local)
	switch {
	case strings.HasPrefix(name, "on"):
		return refuse("event attributes ("+a.Name.Local+") are not allowed", "不允许事件属性（"+a.Name.Local+"）")
	case strings.Contains(compact(a.Value), "javascript:"):
		return refuse("javascript: links are not allowed", "不允许 javascript: 链接")
	case name == "href" && !localRef(a.Value):
		return refuse("references outside the file are not allowed", "不允许引用文件以外的资源")
	case animation && name == "attributename" && strings.HasSuffix(strings.ToLower(strings.TrimSpace(a.Value)), "href"):
		return refuse("animating links is not allowed", "不允许用动画修改链接")
	case name == "style":
		return checkCSS(a.Value)
	}
	return nil
}

// checkCSS refuses @import and url() outside the file.
func checkCSS(css string) *svgReason {
	if strings.Contains(compact(css), "@import") {
		return refuse("CSS @import is not allowed", "不允许 CSS @import")
	}
	for _, m := range cssURL.FindAllStringSubmatch(css, -1) {
		if !localRef(m[1]) {
			return refuse("references outside the file are not allowed", "不允许引用文件以外的资源")
		}
	}
	return nil
}

// localRef reports whether a link stays in the file: a fragment or an
// inline image.
func localRef(v string) bool {
	v = strings.TrimSpace(v)
	return strings.HasPrefix(v, "#") || strings.HasPrefix(strings.ToLower(v), "data:image/")
}

// compact is v in lower case without white space and control characters,
// which browsers skip inside a URL scheme.
func compact(v string) string {
	return strings.Map(func(r rune) rune {
		if r <= ' ' || r == 0x7f {
			return -1
		}
		return r
	}, strings.ToLower(v))
}
