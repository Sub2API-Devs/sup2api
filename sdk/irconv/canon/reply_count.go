package canon

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/tidwall/gjson"
)

// The replies of the token counting protocols (TaskCount): one JSON body
// holding the count, read into and written from Usage{Input, CountOnly}.
// They do not stream.

// countKey is the member a count reply holds the count in.
type countKey string

const (
	anthropicCountKey countKey = "input_tokens"
	geminiCountKey    countKey = "totalTokens"
)

// errCountStream is a count reply asked for as a stream.
var errCountStream = errors.New("convert: a token count reply does not stream")

// countReader reads the count replies of key.
func countReader(key countKey) func(respOpts) eventReader {
	return func(respOpts) eventReader { return countIn{key: key} }
}

// countWriter writes the count replies of key.
func countWriter(key countKey) func(respOpts) eventWriter {
	return func(respOpts) eventWriter { return countOut{key: key} }
}

// countIn is the eventReader of a count protocol, countOut its eventWriter.
type (
	countIn  struct{ key countKey }
	countOut struct{ key countKey }
)

func (r countIn) Event(Event) ([]Delta, error) { return nil, errCountStream }

func (r countIn) End() ([]Delta, error) { return nil, errCountStream }

// JSON reads a count reply. An object without the count counts 0 (Gemini
// leaves out a zero); one with an error object is the upstream's error.
func (r countIn) JSON(body []byte) (*Msg, error) {
	v := gjson.ParseBytes(body)
	if !gjson.ValidBytes(body) || !v.IsObject() {
		return nil, &UpstreamError{Message: "the upstream count reply is not a JSON object"}
	}
	if v.Get("error").Exists() {
		return nil, ErrorAnswer(0, body)
	}
	n := v.Get(string(r.key))
	if n.Exists() && n.Type != gjson.Number {
		return nil, &UpstreamError{Message: fmt.Sprintf("the upstream count reply has a %s that is not a number", r.key)}
	}
	return &Msg{Usage: Usage{Set: true, Input: n.Int(), CountOnly: true}}, nil
}

func (w countOut) Write([]Delta) ([]Event, error) { return nil, errCountStream }

// JSON writes the count of m's usage.
func (w countOut) JSON(m *Msg) ([]byte, error) {
	return json.Marshal(map[string]int64{string(w.key): max(0, m.Usage.Input)})
}

func (w countOut) End() ([]Event, error) { return nil, errCountStream }

func (w countOut) Losses() []Loss { return nil }
