package convert

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"time"
)

// What the transition converters of the image pairs (CONTRACTS §121) use
// to read and write JSON without the IR, kept here until the pairs go
// through it.

// members returns the member names of o in sorted order, removing null
// members (null means "not set").
func members(o jobject) []string {
	names := make([]string, 0, len(o))
	for k, v := range o {
		if v == nil {
			delete(o, k)
			continue
		}
		names = append(names, k)
	}
	slices.Sort(names)
	return names
}

// errUnprepared fails a response conversion on the registry entry.
var errUnprepared = errors.New("convert: response requires a prepared request")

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

// keep removes the null members of o (null means "not set") and the

func jpos(path string, i int) string { return fmt.Sprintf("%s[%d]", path, i) }

func responseCreated(r jobject) int64 {
	if n, ok := r["created_at"].(json.Number); ok {
		if i, err := n.Int64(); err == nil {
			return i
		}
	}
	return time.Now().Unix()
}
