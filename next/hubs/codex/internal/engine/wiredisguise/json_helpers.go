package wiredisguise

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf16"
	"unsafe"

	"github.com/tidwall/gjson"
)

func parseBytesReadOnly(b []byte) gjson.Result {
	if len(b) == 0 {
		return gjson.Result{}
	}
	return gjson.Parse(unsafe.String(unsafe.SliceData(b), len(b)))
}

func offsetInBytes(src []byte, raw string) (int, bool) {
	if len(raw) == 0 || len(src) == 0 {
		return 0, false
	}
	off := int(uintptr(unsafe.Pointer(unsafe.StringData(raw))) - uintptr(unsafe.Pointer(unsafe.SliceData(src))))
	return off, off >= 0 && off <= len(src)-len(raw)
}

func sliceOfResult(src []byte, r gjson.Result) []byte {
	if off, ok := offsetInBytes(src, r.Raw); ok {
		return src[off : off+len(r.Raw)]
	}
	if r.Index > 0 && r.Index+len(r.Raw) <= len(src) {
		return src[r.Index : r.Index+len(r.Raw)]
	}
	return []byte(r.Raw)
}

func marshalJSONNoEscape(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'})
}

func toASCIIJSON(b []byte) string {
	hasNonASCII := false
	for _, c := range b {
		if c >= 0x80 {
			hasNonASCII = true
			break
		}
	}
	if !hasNonASCII {
		return string(b)
	}
	var sb strings.Builder
	sb.Grow(len(b) + 16)
	for _, r := range string(b) {
		if r < 0x80 {
			sb.WriteByte(byte(r))
			continue
		}
		if r <= 0xFFFF {
			fmt.Fprintf(&sb, `\u%04x`, r)
			continue
		}
		r1, r2 := utf16.EncodeRune(r)
		fmt.Fprintf(&sb, `\u%04x\u%04x`, r1, r2)
	}
	return sb.String()
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
