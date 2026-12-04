package irwire

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// rawJSON encodes a decoded JSON value; nil gives no bytes.
func rawJSON(v any) []byte {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		// Values come from decoded JSON and always marshal.
		return nil
	}
	return b
}

// decodeJSON decodes raw as the parsers do: numbers stay json.Number. No
// bytes give nil.
func decodeJSON(raw []byte, what string) (any, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("irwire: %s is not JSON: %w", what, err)
	}
	if dec.More() {
		return nil, fmt.Errorf("irwire: %s holds more than one JSON value", what)
	}
	return v, nil
}

// asFloat reads a finite number.
func asFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case json.Number:
		f, err := strconv.ParseFloat(string(n), 64)
		return f, err == nil && !math.IsInf(f, 0) && !math.IsNaN(f)
	case float64:
		return n, !math.IsInf(n, 0) && !math.IsNaN(n)
	case int64:
		return float64(n), true
	case int:
		return float64(n), true
	}
	return 0, false
}

// asInt reads a whole number written as one.
func asInt(v any) (int64, bool) {
	switch n := v.(type) {
	case json.Number:
		i, err := strconv.ParseInt(string(n), 10, 64)
		return i, err == nil
	case int64:
		return n, true
	case int:
		return int64(n), true
	}
	return 0, false
}

// asStrings reads a list of strings; an empty list is not one (a repeated
// field cannot say "given, empty").
func asStrings(v any) ([]string, bool) {
	switch list := v.(type) {
	case []string:
		return list, len(list) > 0
	case []any:
		out := make([]string, len(list))
		for i, x := range list {
			s, ok := x.(string)
			if !ok {
				return nil, false
			}
			out[i] = s
		}
		return out, len(out) > 0
	}
	return nil, false
}

func floatValue(f float64) json.Number { return json.Number(strconv.FormatFloat(f, 'g', -1, 64)) }
func intValue(i int64) json.Number     { return json.Number(strconv.FormatInt(i, 10)) }

func anyStrings(list []string) []any {
	out := make([]any, len(list))
	for i, s := range list {
		out[i] = s
	}
	return out
}

// splitDataURL splits "data:<mime>;base64,<data>" into its media type and
// bytes; ok only when putting them together again gives url back.
func splitDataURL(url string) (mime string, data []byte, ok bool) {
	meta, enc, found := strings.Cut(url, ",")
	if !found || !strings.HasPrefix(meta, "data:") || !strings.HasSuffix(meta, ";base64") {
		return "", nil, false
	}
	mime = strings.TrimSuffix(strings.TrimPrefix(meta, "data:"), ";base64")
	data, err := base64.StdEncoding.DecodeString(enc)
	if err != nil || len(data) == 0 || joinDataURL(mime, data) != url {
		return "", nil, false
	}
	return mime, data, true
}

func joinDataURL(mime string, data []byte) string {
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
}

// below is the path of a member of the element at src.
func below(src, member string) string {
	if src == "" {
		return member
	}
	return src + "." + member
}

// orPath is path, or fallback when the wire gave none.
func orPath(path, fallback string) string {
	if path != "" {
		return path
	}
	return fallback
}
