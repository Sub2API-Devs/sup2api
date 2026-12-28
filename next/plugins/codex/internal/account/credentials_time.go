package account

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

const unixSecondsCutoff = 100_000_000_000 // 1e11 (~year 5138 in seconds, ~1973 in ms)

func normalizeToUnixMillis(n int64) int64 {
	if n <= 0 {
		return 0
	}
	if n <= unixSecondsCutoff {
		return n * 1000
	}
	return n
}

func parseAnyRFC3339(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func parseTimestampStringMillis(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	if t, ok := parseAnyRFC3339(s); ok {
		ms := t.UnixMilli()
		return max(ms, 0), ms > 0
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
		return normalizeToUnixMillis(n), true
	}
	return 0, false
}

func parseFlexibleNonNegInt64(raw json.RawMessage) (int64, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, false
	}
	var n int64
	if json.Unmarshal(trimmed, &n) == nil && n >= 0 {
		return n, n > 0
	}
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		v, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		if err == nil && v >= 0 {
			return v, v > 0
		}
	}
	return 0, false
}

func parseFlexibleUnixSeconds(raw json.RawMessage) (int64, bool) {
	if n, ok := parseFlexibleNonNegInt64(raw); ok {
		if n > unixSecondsCutoff {
			n /= 1000
		}
		return n, true
	}
	var s string
	if json.Unmarshal(bytes.TrimSpace(raw), &s) == nil {
		if t, ok := parseAnyRFC3339(s); ok && t.Unix() > 0 {
			return t.Unix(), true
		}
	}
	return 0, false
}

func parseFlexibleUnixMillis(raw json.RawMessage) (int64, bool) {
	if n, ok := parseFlexibleNonNegInt64(raw); ok {
		return normalizeToUnixMillis(n), true
	}
	var s string
	if json.Unmarshal(bytes.TrimSpace(raw), &s) == nil {
		return parseTimestampStringMillis(s)
	}
	return 0, false
}

func normalizeMapNonNegInt(m credMap, key string) (bool, *pluginv1.ValidateCredentialsResponse) {
	raw, present := m[key]
	if !present {
		return false, nil
	}
	msg := key + " must be a non-negative integer / " + key + " 必须是非负整数"
	switch v := raw.(type) {
	case nil:
		delete(m, key)
		return true, nil
	case float64:
		if v < 0 || v != math.Trunc(v) || v >= math.MaxInt64 {
			return false, invalidCredField(key, "pattern", msg)
		}
		if v == 0 {
			delete(m, key)
			return true, nil
		}
		return false, nil
	case string:
		if v == "" {
			delete(m, key)
			return true, nil
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return false, invalidCredField(key, "pattern", msg)
		}
		if n == 0 {
			delete(m, key)
		} else {
			m[key] = n
		}
		return true, nil
	default:
		return false, invalidCredField(key, "pattern", msg)
	}
}

func normalizeMapUnixTime(m credMap, key string) (bool, *pluginv1.ValidateCredentialsResponse) {
	raw, present := m[key]
	if !present {
		return false, nil
	}
	msg := key + " must be Unix seconds or RFC 3339 / " + key + " 必须是 Unix 秒或 RFC 3339 时间"
	switch v := raw.(type) {
	case nil:
		delete(m, key)
		return true, nil
	case float64:
		if v < 0 || v != math.Trunc(v) || v >= math.MaxInt64 {
			return false, invalidCredField(key, "pattern", msg)
		}
		if v == 0 {
			delete(m, key)
			return true, nil
		}
		return false, nil
	case string:
		if v == "" {
			delete(m, key)
			return true, nil
		}
		if t, ok := parseAnyRFC3339(v); ok {
			return setOrDeletePositiveInt64(m, key, t.Unix()), nil
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return false, invalidCredField(key, "pattern", msg)
		}
		return setOrDeletePositiveInt64(m, key, n), nil
	default:
		return false, invalidCredField(key, "pattern", msg)
	}
}

func normalizeMapUnixMillis(m credMap, key string) (bool, *pluginv1.ValidateCredentialsResponse) {
	raw, present := m[key]
	if !present {
		return false, nil
	}
	msg := key + " must be Unix seconds, Unix milliseconds, or RFC 3339 / " + key + " 必须是 Unix 时间戳或 RFC 3339 时间"
	switch v := raw.(type) {
	case nil:
		delete(m, key)
		return true, nil
	case float64:
		if v < 0 || v != math.Trunc(v) || v >= math.MaxInt64 {
			return false, invalidCredField(key, "pattern", msg)
		}
		n := int64(v)
		if n == 0 {
			delete(m, key)
			return true, nil
		}
		ms := normalizeToUnixMillis(n)
		if ms != n {
			m[key] = ms
			return true, nil
		}
		return false, nil
	case string:
		if v == "" {
			delete(m, key)
			return true, nil
		}
		if t, ok := parseAnyRFC3339(v); ok {
			return setOrDeletePositiveInt64(m, key, t.UnixMilli()), nil
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return false, invalidCredField(key, "pattern", msg)
		}
		return setOrDeletePositiveInt64(m, key, normalizeToUnixMillis(n)), nil
	default:
		return false, invalidCredField(key, "pattern", msg)
	}
}

func setOrDeletePositiveInt64(m credMap, key string, val int64) bool {
	if val <= 0 {
		delete(m, key)
	} else {
		m[key] = val
	}
	return true
}
