// Package codexprim provides pure stdlib-only primitives shared across the
// codex plugin packages (UUIDv4/v5/v7, User-Agent OS classification, and
// official client identity helpers).
package codexprim

import (
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"sync/atomic"
)

var (
	runtimeFallbackSalt               string
	deterministicFallbackSaltOverride atomic.Pointer[string]
)

func init() {
	var b [32]byte
	_, _ = rand.Read(b[:])
	runtimeFallbackSalt = hex.EncodeToString(b[:])
}

// SetDeterministicFallbackSaltForTesting overrides the per-process random salt used by
// AccountInstallationID when seed is non-empty, or restores runtimeFallbackSalt when empty.
func SetDeterministicFallbackSaltForTesting(seed string) {
	if seed == "" {
		deterministicFallbackSaltOverride.Store(nil)
		return
	}
	s := seed
	deterministicFallbackSaltOverride.Store(&s)
}

func currentFallbackSalt() string {
	if p := deterministicFallbackSaltOverride.Load(); p != nil && *p != "" {
		return *p
	}
	return runtimeFallbackSalt
}

// LegacyDeterministicInstallationID returns the pre-0.180.0 unsalted deterministic
// installation ID, retained strictly to detect and rotate historical weak IDs.
func LegacyDeterministicInstallationID(accountID int64) string {
	return DeterministicUUIDv4("codex-installation:" + strconv.FormatInt(accountID, 10))
}

// AccountInstallationID derives a per-process salted UUIDv4 fallback installation ID
// for accountID, blocking cross-deployment rainbow-table and small-ID collisions.
func AccountInstallationID(accountID int64) string {
	return DeterministicUUIDv4("codex-installation:v2", currentFallbackSalt(), strconv.FormatInt(accountID, 10))
}

// UUIDNamespaceOID is RFC 9562 NameSpace_OID (6ba7b812-9dad-11d1-80b4-00c04fd430c8),
// used by codex-rs/thread-context-ids to derive deterministic UUIDv5 item IDs.
var UUIDNamespaceOID = [16]byte{
	0x6b, 0xa7, 0xb8, 0x12,
	0x9d, 0xad,
	0x11, 0xd1,
	0x80, 0xb4,
	0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8,
}

const (
	// MinPlausibleUUIDv7Ms is 2024-01-01T00:00:00Z in Unix milliseconds.
	MinPlausibleUUIDv7Ms int64 = 1704067200000
	// FallbackEpoch2026Ms is 2026-01-01T00:00:00Z in Unix milliseconds.
	FallbackEpoch2026Ms int64 = 1767225600000
	// MaxFutureUUIDv7SkewMs is the 5-minute clock-skew ceiling for client UUIDv7 timestamps.
	MaxFutureUUIDv7SkewMs int64 = 5 * 60 * 1000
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

// DeterministicUUIDv4 derives a deterministic RFC 9562 UUIDv4 from SHA-256 over
// NUL-separated parts.
func DeterministicUUIDv4(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	var b [16]byte
	copy(b[:], sum[:16])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return FormatUUID(b)
}

// UUIDv5Bytes computes the 16 raw bytes of RFC 9562 Section 5.5 UUIDv5 (SHA-1(ns || name)).
func UUIDv5Bytes(ns [16]byte, name []byte) [16]byte {
	h := sha1.New()
	h.Write(ns[:])
	h.Write(name)
	var sum [20]byte
	h.Sum(sum[:0])
	var out [16]byte
	copy(out[:], sum[:16])
	out[6] = (out[6] & 0x0f) | 0x50
	out[8] = (out[8] & 0x3f) | 0x80
	return out
}

// UUIDv5 computes a canonical lowercase RFC 9562 Section 5.5 UUIDv5 string.
func UUIDv5(ns [16]byte, name []byte) string {
	return FormatUUID(UUIDv5Bytes(ns, name))
}

// NewUUIDv7At generates a random RFC 9562 UUIDv7 seeded with the 48-bit Unix
// millisecond timestamp unixMs.
func NewUUIDv7At(unixMs int64) string {
	if unixMs < 0 {
		unixMs = 0
	}
	var b [16]byte
	_, _ = rand.Read(b[:])
	PutUUIDv7UnixMs(&b, unixMs)
	b[6] = (b[6] & 0x0f) | 0x70
	b[8] = (b[8] & 0x3f) | 0x80
	return FormatUUID(b)
}

// ExtractUUIDv7UnixMs extracts the 48-bit big-endian Unix millisecond timestamp
// from a valid RFC 9562 UUIDv7 string.
func ExtractUUIDv7UnixMs(s string) (int64, bool) {
	b, ver, ok := ParseUUIDBytes(s)
	if !ok || ver != 7 {
		return 0, false
	}
	ts := int64(b[0])<<40 | int64(b[1])<<32 | int64(b[2])<<24 |
		int64(b[3])<<16 | int64(b[4])<<8 | int64(b[5])
	return ts, true
}

// RewriteUUIDv7Timestamp overwrites the 48-bit Unix millisecond timestamp of
// an existing RFC 9562 UUIDv7 while keeping its 74 random bits intact.
func RewriteUUIDv7Timestamp(s string, unixMs int64) (string, bool) {
	b, ver, ok := ParseUUIDBytes(s)
	if !ok || ver != 7 {
		return "", false
	}
	if unixMs < 0 {
		unixMs = 0
	}
	PutUUIDv7UnixMs(&b, unixMs)
	return FormatUUID(b), true
}

// IsValidUUID reports whether s is a valid canonical RFC 9562 UUID.
func IsValidUUID(s string) bool {
	_, _, ok := ParseUUIDBytes(s)
	return ok
}

// IsUUIDv4 reports whether s is a valid canonical RFC 9562 UUIDv4.
func IsUUIDv4(s string) bool {
	_, ver, ok := ParseUUIDBytes(s)
	return ok && ver == 4
}

// IsValidUUIDv4 reports whether s is a valid canonical RFC 9562 UUIDv4.
func IsValidUUIDv4(s string) bool {
	return IsUUIDv4(s)
}

// IsUUIDv7 reports whether s is a valid canonical RFC 9562 UUIDv7.
func IsUUIDv7(s string) bool {
	_, ver, ok := ParseUUIDBytes(s)
	return ok && ver == 7
}

// IsPlausibleTimestampMs reports whether tsMs is at least MinPlausibleUUIDv7Ms
// and, when refNowMs >= MinPlausibleUUIDv7Ms, at most refNowMs + MaxFutureUUIDv7SkewMs.
func IsPlausibleTimestampMs(tsMs, refNowMs int64) bool {
	if tsMs < MinPlausibleUUIDv7Ms {
		return false
	}
	if refNowMs >= MinPlausibleUUIDv7Ms && tsMs > refNowMs+MaxFutureUUIDv7SkewMs {
		return false
	}
	return true
}

// PutUUIDv7UnixMs writes the 48-bit big-endian Unix millisecond timestamp into b[0:6],
// clamping negative values to 0.
func PutUUIDv7UnixMs(b *[16]byte, unixMs int64) {
	if unixMs < 0 {
		unixMs = 0
	}
	b[0] = byte(unixMs >> 40)
	b[1] = byte(unixMs >> 32)
	b[2] = byte(unixMs >> 24)
	b[3] = byte(unixMs >> 16)
	b[4] = byte(unixMs >> 8)
	b[5] = byte(unixMs)
}
