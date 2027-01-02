package canon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
)

// Helpers reading a decoded JSON request: each names the path of a member
// that is not what it should be.

type jobject = map[string]any

// conversionError names the offending request or response path.
type conversionError struct{ path, reason string }

func (e *conversionError) Error() string {
	return "unsupported_conversion: " + e.path + ": " + e.reason
}

func cfail(path, reason string) error { return &conversionError{path, reason} }

func decodeJObject(raw []byte, path string) (jobject, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, cfail(path, "invalid JSON")
	}
	if dec.Decode(new(any)) != io.EOF {
		return nil, cfail(path, "multiple JSON values")
	}
	o, ok := v.(map[string]any)
	if !ok || o == nil {
		return nil, cfail(path, "expected object")
	}
	return o, nil
}

func jobj(v any, path string) (jobject, error) {
	o, ok := v.(map[string]any)
	if !ok || o == nil {
		return nil, cfail(path, "expected object")
	}
	return o, nil
}

func jlist(v any, path string) ([]any, error) {
	a, ok := v.([]any)
	if !ok {
		return nil, cfail(path, "expected array")
	}
	return a, nil
}

func jstr(v any, path string) (string, error) {
	s, ok := v.(string)
	if !ok {
		return "", cfail(path, "expected string")
	}
	return s, nil
}

func jnonempty(v any, path string) (string, error) {
	s, err := jstr(v, path)
	if err == nil && s == "" {
		err = cfail(path, "expected nonempty string")
	}
	return s, err
}

func jbool(v any, path string) (bool, error) {
	b, ok := v.(bool)
	if !ok {
		return false, cfail(path, "expected boolean")
	}
	return b, nil
}

func jnumber(v any, path string) (json.Number, error) {
	n, ok := v.(json.Number)
	if !ok {
		return "", cfail(path, "expected number")
	}
	return n, nil
}

func jint(v any, path string, lo, hi int64) (int64, error) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, cfail(path, "expected integer")
	}
	i, err := strconv.ParseInt(string(n), 10, 64)
	if err != nil || i < lo || i > hi {
		return 0, cfail(path, "integer out of range")
	}
	return i, nil
}

func jpos(path string, i int) string { return fmt.Sprintf("%s[%d]", path, i) }

// isZero reports a JSON number equal to zero.
func isZero(v any) bool {
	n, ok := v.(json.Number)
	if !ok {
		return false
	}
	f, err := strconv.ParseFloat(string(n), 64)
	return err == nil && f == 0
}

func isEmpty(v any) bool {
	switch x := v.(type) {
	case string:
		return x == ""
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	return false
}

// chatDropped are Chat Completions fields without an equivalent in the IR
// whose absence keeps the request correct; they are left out and recorded
// unless their value is the Chat default (neutral).
var chatDropped = map[string]func(any) bool{
	"logprobs":          func(v any) bool { return v == false },
	"top_logprobs":      isZero,
	"logit_bias":        isEmpty,
	"presence_penalty":  isZero,
	"frequency_penalty": isZero,
	"stop":              isEmpty,
	"seed":              func(any) bool { return false },
	"prediction":        func(any) bool { return false },
}
