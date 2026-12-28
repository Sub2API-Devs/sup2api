// Package codexprim provides pure stdlib-only primitives shared across the
// thin codex plugin packages (RFC 9562 UUIDv4 helpers, HTTP header validation,
// and ChatGPT plan identifier normalization).
package codexprim

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
)

// FormatUUID formats 16 raw UUID bytes into a canonical lowercase 36-byte
// hyphenated UUID string.
func FormatUUID(b [16]byte) string {
	var buf [36]byte
	hex.Encode(buf[0:8], b[0:4])
	buf[8] = '-'
	hex.Encode(buf[9:13], b[4:6])
	buf[13] = '-'
	hex.Encode(buf[14:18], b[6:8])
	buf[18] = '-'
	hex.Encode(buf[19:23], b[8:10])
	buf[23] = '-'
	hex.Encode(buf[24:36], b[10:16])
	return string(buf[:])
}

// ParseUUIDBytes parses a canonical 36-byte hyphenated RFC 9562 UUID string
// (trimming outer whitespace) and returns its 16 bytes and 4-bit version.
func ParseUUIDBytes(s string) (out [16]byte, version byte, ok bool) {
	s = strings.TrimSpace(s)
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return out, 0, false
	}
	var hexBuf [32]byte
	copy(hexBuf[0:8], s[0:8])
	copy(hexBuf[8:12], s[9:13])
	copy(hexBuf[12:16], s[14:18])
	copy(hexBuf[16:20], s[19:23])
	copy(hexBuf[20:32], s[24:36])
	if _, err := hex.Decode(out[:], hexBuf[:]); err != nil {
		return [16]byte{}, 0, false
	}
	if (out[8] & 0xc0) != 0x80 {
		return [16]byte{}, 0, false
	}
	return out, out[6] >> 4, true
}

// NewUUIDv4 generates a random RFC 9562 UUIDv4 string.
func NewUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return FormatUUID(b)
}

// IsUUIDv4 reports whether s is a valid canonical RFC 9562 UUIDv4.
func IsUUIDv4(s string) bool {
	_, ver, ok := ParseUUIDBytes(s)
	return ok && ver == 4
}
