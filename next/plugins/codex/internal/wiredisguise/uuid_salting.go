// Package wiredisguise implements pure, stateless single-pass inbound inspection
// and official codex-rs 0.179.0 wire request/header shaping with zero locks,
// zero goroutines, and zero host KV dependencies.
package wiredisguise

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf16"
	"unsafe"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
)

const (
	minPlausibleUUIDv7Ms  int64 = 946_684_800_000   // 2000-01-01T00:00:00Z
	maxFutureUUIDv7SkewMs int64 = 5 * 60_000        // 5 minutes clock skew upper bound
	fallbackEpoch2026Ms   int64 = 1_767_225_600_000 // 2026-01-01T00:00:00Z
	fallbackSpanMs        int64 = 60 * 86_400_000   // 60 days in ms

	maxTurnMetadataBytes = 8096
	bodyHashSampleBytes  = 4096
)

// AccountFixedSalt derives the permanent cryptographic salt and effective UUIDv4
// installation ID for accountID.
func AccountFixedSalt(accountID int64, savedInstallID string) (salt, baseInstallID string) {
	baseInstallID = cmp.Or(strings.TrimSpace(savedInstallID), codexprim.AccountInstallationID(accountID))
	seed := "sub2api-codex-salt:v1:" + baseInstallID + ":" + strconv.FormatInt(accountID, 10)
	return codexprim.ShortSHA256Hex(seed, 16), baseInstallID
}

// ThreadContentUUIDv5 computes Uuid::new_v5(&Uuid::new_v5(&NAMESPACE_OID, threadID), content)
// matching codex-rs/thread-context-ids/src/lib.rs.
func ThreadContentUUIDv5(threadID string, content []byte) string {
	ns := codexprim.UUIDv5Bytes(codexprim.UUIDNamespaceOID, []byte(threadID))
	return codexprim.UUIDv5(ns, content)
}

func isPlausibleTimestampMs(tsMs, nowMs int64) bool {
	if tsMs < minPlausibleUUIDv7Ms {
		return false
	}
	if nowMs >= minPlausibleUUIDv7Ms && tsMs > nowMs+maxFutureUUIDv7SkewMs {
		return false
	}
	return true
}

// CanonicalUUIDv7At returns canonical lowercase s when s is a valid UUIDv7
// with a plausible timestamp at nowMs.
func CanonicalUUIDv7At(s string, nowMs int64) (string, bool) {
	b, ver, ok := codexprim.ParseUUIDBytes(s)
	if !ok || ver != 7 {
		return "", false
	}
	ts := int64(b[0])<<40 | int64(b[1])<<32 | int64(b[2])<<24 |
		int64(b[3])<<16 | int64(b[4])<<8 | int64(b[5])
	if !isPlausibleTimestampMs(ts, nowMs) {
		return "", false
	}
	return codexprim.FormatUUID(b), true
}

func uuidV7TimestampMs(u string) int64 {
	if ts, ok := codexprim.ExtractUUIDv7UnixMs(u); ok && ts >= minPlausibleUUIDv7Ms {
		return ts
	}
	return 0
}

// ResolveEntityUUIDv7 preserves valid client UUIDv7s unless forceSalted is true,
// falling back to deterministic salted UUIDv7 derivation.
func ResolveEntityUUIDv7(salt string, apiKeyID int64, raw string, explicitTsMs, nowMs int64, forceSalted bool) string {
	if !forceSalted {
		if u, ok := CanonicalUUIDv7At(raw, nowMs); ok {
			return u
		}
	}
	return SaltedEntityUUIDv7(salt, apiKeyID, raw, explicitTsMs, nowMs)
}

// SaltedEntityUUIDv7 derives a deterministic account- and key-salted UUIDv7.
func SaltedEntityUUIDv7(salt string, apiKeyID int64, raw string, explicitTsMs, nowMs int64) string {
	canon := strings.TrimSpace(raw)
	var tsMs int64
	if parsed, ver, ok := codexprim.ParseUUIDBytes(canon); ok {
		canon = strings.ToLower(canon)
		if ver == 7 {
			origTs := int64(parsed[0])<<40 | int64(parsed[1])<<32 | int64(parsed[2])<<24 |
				int64(parsed[3])<<16 | int64(parsed[4])<<8 | int64(parsed[5])
			if isPlausibleTimestampMs(origTs, nowMs) {
				tsMs = origTs
				if nowMs >= minPlausibleUUIDv7Ms && tsMs > nowMs {
					tsMs = nowMs
				}
			}
		}
	}
	sum := sha256.Sum256([]byte(salt + ":" + strconv.FormatInt(apiKeyID, 10) + ":entity:" + canon))
	if tsMs == 0 {
		if isPlausibleTimestampMs(explicitTsMs, nowMs) {
			tsMs = explicitTsMs
		} else {
			tsMs = fallbackEpoch2026Ms + int64(binary.BigEndian.Uint32(sum[0:4]))%fallbackSpanMs
			if nowMs >= minPlausibleUUIDv7Ms && tsMs > nowMs-60_000 {
				tsMs = nowMs - 60_000
			}
		}
	}
	var out [16]byte
	copy(out[:], sum[:16])
	codexprim.PutUUIDv7UnixMs(&out, tsMs)
	out[6] = (out[6] & 0x0f) | 0x70
	out[8] = (out[8] & 0x3f) | 0x80
	return codexprim.FormatUUID(out)
}

func saltedUUIDv4(salt string, apiKeyID int64, domain, raw string) string {
	canon := strings.TrimSpace(raw)
	if codexprim.IsValidUUID(canon) {
		canon = strings.ToLower(canon)
	}
	return hashedUUID(salt+":"+strconv.FormatInt(apiKeyID, 10)+":"+domain+":"+canon, 0x40)
}

func saltedUUIDv5(salt string, apiKeyID int64, raw string) string {
	canon := strings.ToLower(strings.TrimSpace(raw))
	return hashedUUID(salt+":"+strconv.FormatInt(apiKeyID, 10)+":uuid5:"+canon, 0x50)
}

func hashedUUID(seed string, versionNibble byte) string {
	sum := sha256.Sum256([]byte(seed))
	var b [16]byte
	copy(b[:], sum[:16])
	b[6] = (b[6] & 0x0f) | versionNibble
	b[8] = (b[8] & 0x3f) | 0x80
	return codexprim.FormatUUID(b)
}

// ParseClientWindowID parses "<thread_id>:<non_negative_int>".
func ParseClientWindowID(windowID string) (lhs string, num int, ok bool) {
	trimmed := strings.TrimSpace(windowID)
	idx := strings.LastIndexByte(trimmed, ':')
	if idx <= 0 {
		return "", 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(trimmed[idx+1:]))
	if err != nil || n < 0 {
		return "", 0, false
	}
	return strings.TrimSpace(trimmed[:idx]), n, true
}

func bodyDigestSeed(body []byte) string {
	h := sha256.New()
	var lenBuf [24]byte
	h.Write(strconv.AppendInt(lenBuf[:0], int64(len(body)), 10))
	h.Write([]byte{':'})
	sample := body
	if len(sample) > bodyHashSampleBytes {
		sample = sample[:bodyHashSampleBytes]
	}
	h.Write(sample)
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:16])
}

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

func inboundHeader(headers map[string]string, name string) string {
	if len(headers) == 0 {
		return ""
	}
	if v, ok := headers[name]; ok {
		return strings.TrimSpace(v)
	}
	for k, v := range headers {
		if strings.EqualFold(k, name) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
