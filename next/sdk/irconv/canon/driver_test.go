package canon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
)

// The tests drive two sides as one pair, the way the core's gateway does:
// a client request through Inbound.Parse and Outbound.Build, the reply
// through the Outbound's Reader and the Inbound's Writer.

var update = flag.Bool("update", false, "rewrite the want files of the snapshots")

// Options are the request facts a test gives a pair.
type Options struct {
	Ctx                    context.Context
	Model, UpstreamModel   string
	Stream                 bool
	Fetch                  MediaFetcher
	ClaudeDefaultMaxTokens func(model string) int
	SignatureBinding       string
	NoSignatureReplay      bool
}

// Grade is the grade of a pair as the core's registry gives it: good
// within a platform, fair across two.
type Grade int8

const (
	GradeGood Grade = 1
	GradeFair Grade = 2
)

type (
	Converter       = *pairConverter
	StreamConverter = *pairStream
)

// HeadReporter is what the core asks a writer while it holds the head of
// a stream.
type HeadReporter interface {
	Answered() bool
	Failed() *UpstreamError
}

// Losses returns the losses c reports, nil when it reports none.
func Losses(c any) []Loss {
	if r, ok := c.(LossReporter); ok {
		return r.Losses()
	}
	return nil
}

// testRegistry resolves the pairs of the built-in protocols.
type testRegistry struct{}

func Default() testRegistry { return testRegistry{} }

// Resolve returns the pair of two built-in protocols, none for two of one
// API.
func (testRegistry) Resolve(from, to string) (Converter, bool) {
	in, ok1 := Builtin(from)
	out, ok2 := Builtin(to)
	if !ok1 || !ok2 || cmp.Or(in.API, in.Name) == cmp.Or(out.API, out.Name) {
		return nil, false
	}
	grade := GradeFair
	if PlatformOf(from) == PlatformOf(to) {
		grade = GradeGood
	}
	return &pairConverter{from: from, to: to, grade: grade, in: in.Inbound, out: out.Outbound}, true
}

func assembled(from, to string) (*pairConverter, bool) { return Default().Resolve(from, to) }

// testSignatures is a SignatureCodec of the tests: "sig1.<family>.<binding>.<signature>"
// as a thinking signature, "<id>~sig1~<family>~<binding>~<base64url signature>" as
// a tool id. Like the core's it carries Gemini signatures only, under a
// binding. A value with the marker that does not read is foreign.
var testSignatures SignatureCodec = testCodec{}

type testCodec struct{}

func (testCodec) carries(by Signer) bool { return by.Family == PlatformGemini && by.Binding != "" }

func (c testCodec) WrapThinking(by Signer, signature string) string {
	if !c.carries(by) {
		return ""
	}
	return "sig1." + by.Family + "." + by.Binding + "." + signature
}

func (c testCodec) WrapToolID(id string, by Signer, signature string) string {
	if !c.carries(by) {
		return id
	}
	return id + "~sig1~" + by.Family + "~" + by.Binding + "~" + base64.RawURLEncoding.EncodeToString([]byte(signature))
}

func (testCodec) UnwrapThinking(value string) (Signed, SigState) {
	rest, ok := strings.CutPrefix(value, "sig1.")
	if !ok {
		return Signed{}, SigNone
	}
	f := strings.SplitN(rest, ".", 3)
	if len(f) != 3 || f[2] == "" {
		return Signed{}, SigForeign
	}
	return Signed{Signature: f[2], By: Signer{Family: f[0], Binding: f[1]}}, SigOwn
}

func (testCodec) UnwrapToolID(id string) (Signed, SigState) {
	orig, rest, ok := strings.Cut(id, "~sig1~")
	if !ok {
		return Signed{}, SigNone
	}
	f := strings.Split(rest, "~")
	if len(f) != 3 {
		return Signed{}, SigForeign
	}
	sig, err := base64.RawURLEncoding.DecodeString(f[2])
	if err != nil {
		return Signed{}, SigForeign
	}
	return Signed{ID: orig, Signature: string(sig), By: Signer{Family: f[0], Binding: f[1]}}, SigOwn
}

var errUnbound = errors.New("convert: response requires a prepared request")

// pairConverter serves a pair with the Inbound of its client protocol and
// the Outbound of its upstream protocol, as the Converter the gateway
// drives (the transition until the gateway drives the sides itself).
type pairConverter struct {
	from, to string
	grade    Grade
	in       Inbound
	out      Outbound

	// Set on the bound converter returned by Prepare.
	req      *Request
	built    *Built
	reqLost  []Loss
	mu       sync.Mutex
	respLost []Loss // of the latest response or stream
}

func (p *pairConverter) From() string { return p.from }
func (p *pairConverter) To() string   { return p.to }
func (p *pairConverter) Grade() Grade { return p.grade }

// Prepare parses and builds the request and returns a copy bound to it.
func (p *pairConverter) Prepare(body []byte, opt Options) (Converter, []byte, error) {
	req, built, lost, err := p.request(body, opt)
	if err != nil {
		return nil, nil, err
	}
	return &pairConverter{from: p.from, to: p.to, grade: p.grade, in: p.in, out: p.out,
		req: req, built: built, reqLost: lost}, built.Body, nil
}

// request takes a client request through the two sides; the losses are
// those of both.
func (p *pairConverter) request(body []byte, opt Options) (*Request, *Built, []Loss, error) {
	ctx := opt.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	req, parsed, err := p.in.Parse(ctx, ParseInput{Body: body, PathParams: map[string]string{ParamModel: opt.Model}, Signature: testSignatures})
	if err != nil {
		return nil, nil, nil, err
	}
	built, err := p.out.Build(ctx, req, BuildOptions{
		UpstreamModel: opt.UpstreamModel, SignatureBinding: opt.SignatureBinding, NoSignatureReplay: opt.NoSignatureReplay,
		Fetch: opt.Fetch, ClaudeDefaultMaxTokens: opt.ClaudeDefaultMaxTokens,
	})
	if err != nil {
		return nil, nil, nil, err
	}
	return req, built, SortLosses(append(parsed, built.Losses...)), nil
}

// open starts reading and writing one reply to the bound request.
func (p *pairConverter) open(stream bool) (Reader, Writer, error) {
	if p.built == nil {
		return nil, nil, errUnbound
	}
	r, err := p.out.NewReader(ReadOpen{Stream: stream, Built: p.built})
	if err != nil {
		return nil, nil, err
	}
	w, err := p.in.NewWriter(WriteOpen{Stream: stream, Request: p.req, Signature: testSignatures})
	return r, w, err
}

// Response reads the complete upstream body and writes the client's.
func (p *pairConverter) Response(body []byte) ([]byte, error) {
	r, w, err := p.open(false)
	if err != nil {
		return nil, err
	}
	if _, err := r.Feed(body); err != nil {
		return nil, err
	}
	ds, err := r.Close()
	if err != nil {
		return nil, err
	}
	defer p.setRespLosses(r, w)
	if _, err := w.Write(ds); err != nil {
		return nil, err
	}
	return w.Close()
}

// NewStream starts a new reader and writer.
func (p *pairConverter) NewStream() StreamConverter {
	r, w, err := p.open(true)
	return &pairStream{p: p, r: r, w: w, err: err}
}

// Losses implements LossReporter: the request losses, then those of the
// latest response or stream.
func (p *pairConverter) Losses() []Loss {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.reqLost)+len(p.respLost) == 0 {
		return nil
	}
	return SortLosses(append(append([]Loss(nil), p.reqLost...), p.respLost...))
}

// setRespLosses records the response losses of a reader and writer.
func (p *pairConverter) setRespLosses(r Reader, w Writer) {
	list := append(Losses(r), Losses(w)...)
	p.mu.Lock()
	p.respLost = list
	p.mu.Unlock()
}

// pairStream feeds the upstream's events through a Reader into a Writer,
// as the bytes they are on the wire.
type pairStream struct {
	p   *pairConverter
	r   Reader
	w   Writer
	err error // of opening them
	buf []byte
}

func (s *pairStream) Event(ev Event) ([]Event, error) {
	if s.err != nil {
		return nil, s.err
	}
	s.buf = AppendSSE(s.buf[:0], ev)
	ds, err := s.r.Feed(s.buf)
	if err != nil {
		return nil, err
	}
	out, err := s.w.Write(ds)
	if err != nil {
		return nil, err
	}
	return ParseSSE(out), nil
}

func (s *pairStream) Flush() ([]Event, error) {
	if s.err != nil {
		return nil, s.err
	}
	defer s.p.setRespLosses(s.r, s.w)
	ds, err := s.r.Close()
	if err != nil {
		return nil, err
	}
	out, err := s.w.Write(ds)
	if err != nil {
		return nil, err
	}
	end, err := s.w.Close()
	evs := ParseSSE(append(out, end...))
	if err != nil {
		return evs, err
	}
	if f := s.Failed(); f != nil {
		return evs, &StreamError{UpstreamError: *f}
	}
	return evs, nil
}

// Answered implements HeadReporter for a writer that reports its content;
// one that does not is taken as answered, so it is never held.
func (s *pairStream) Answered() bool {
	h, ok := s.w.(HeadReporter)
	return !ok || h.Answered()
}

// Failed implements HeadReporter.
func (s *pairStream) Failed() *UpstreamError {
	if h, ok := s.w.(HeadReporter); ok {
		return h.Failed()
	}
	return nil
}

// readerFor and writerFor return the event reader and writer of a built-in
// protocol, nil when it is none.
func readerFor(protocol string) func(respOpts) eventReader {
	if p := builtinProtocols[protocol]; p != nil {
		return p.reader
	}
	return nil
}

func writerFor(protocol string) func(respOpts) eventWriter {
	if p := builtinProtocols[protocol]; p != nil {
		return p.writer
	}
	return nil
}

// req runs the request side of a pair: the upstream body, what the reply
// needs of the request, and the losses added to l.
func (p *pairConverter) convert(body []byte, opt Options, l *losses) ([]byte, respOpts, error) {
	req, built, lost, err := p.request(body, opt)
	if err != nil {
		return nil, respOpts{}, err
	}
	l.list = append(l.list, lost...)
	ro := respOpts{model: req.Model, includeUsage: req.Reply.IncludeUsage, legacyFunctions: req.Reply.LegacyFunctions, customTools: built.customTools}
	return built.Body, ro, nil
}

// fakeSide is a side whose requests are scripted: parse and build stand in
// for Parse and Build, the replies are those of the built-in protocol.
type fakeSide struct {
	*builtinProtocol
	parse func(body []byte) (*Request, []Loss, error)
	build func(req *Request) (*Built, error)
}

func (s fakeSide) Parse(_ context.Context, in ParseInput) (*Request, []Loss, error) {
	return s.parse(in.Body)
}

func (s fakeSide) Build(_ context.Context, req *Request, _ BuildOptions) (*Built, error) {
	return s.build(req)
}

type noSide struct{ name string }

func (noSide) Parse(context.Context, ParseInput) (*Request, []Loss, error) {
	return &Request{}, nil, nil
}
func (noSide) NewWriter(WriteOpen) (Writer, error) { return nil, errors.New("no writer") }
func (noSide) Build(context.Context, *Request, BuildOptions) (*Built, error) {
	return &Built{}, nil
}
func (noSide) NewReader(ReadOpen) (Reader, error) { return nil, errors.New("no reader") }

// runStream feeds events through a new stream of c and returns the client
// stream in wire format.
func runStream(c Converter, evs []Event) ([]byte, error) {
	out, err := runEvents(c.NewStream(), evs)
	var buf []byte
	for _, ev := range out {
		buf = AppendSSE(buf, ev)
	}
	return buf, err
}

// runEvents feeds events one by one, then flushes; it stops at the first
// error and returns what was produced until then.
func runEvents(sc StreamConverter, evs []Event) ([]Event, error) {
	var out []Event
	for _, ev := range evs {
		got, err := sc.Event(ev)
		out = append(out, cloneEvents(got)...)
		if err != nil {
			return out, err
		}
	}
	got, err := sc.Flush()
	return append(out, cloneEvents(got)...), err
}

func cloneEvents(evs []Event) []Event {
	out := make([]Event, len(evs))
	for i, ev := range evs {
		out[i] = Event{Name: ev.Name, Data: bytes.Clone(ev.Data)}
	}
	return out
}

// parseSSE splits a wire-format stream into events, as the gateway does.
func parseSSE(b []byte) []Event {
	var out []Event
	var cur Event
	has := false
	flush := func() {
		if has {
			out = append(out, cur)
		}
		cur, has = Event{}, false
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, "event:"):
			cur.Name, has = strings.TrimSpace(line[len("event:"):]), true
		case strings.HasPrefix(line, "data:"):
			d := strings.TrimPrefix(line[len("data:"):], " ")
			if len(cur.Data) > 0 {
				cur.Data = append(cur.Data, '\n')
			}
			cur.Data, has = append(cur.Data, d...), true
		}
	}
	flush()
	return out
}

// lossJSON renders losses by category, without empty categories; response
// losses only (paths under "response.") or request losses only.
func lossJSON(ls []Loss, response bool) []byte {
	out := map[LossCategory][]string{}
	for _, l := range ls {
		if strings.HasPrefix(l.Path, "response.") != response {
			continue
		}
		p := l.Path
		if !slices.Contains(out[l.Category], p) {
			out[l.Category] = append(out[l.Category], p)
		}
	}
	for _, v := range out {
		slices.Sort(v)
	}
	b, _ := json.Marshal(out)
	return b
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

var (
	hexID     = regexp.MustCompile(`[0-9a-fA-F]{32,}`)
	timeField = map[string]bool{"created": true, "created_at": true}
)

// normalizeValue replaces long hex ids and creation timestamps.
func normalizeValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if _, num := e.(json.Number); num && timeField[k] {
				x[k] = json.Number("0")
				continue
			}
			x[k] = normalizeValue(e)
		}
	case []any:
		for i, e := range x {
			x[i] = normalizeValue(e)
		}
	case string:
		return hexID.ReplaceAllString(x, "<hex>")
	}
	return v
}

// normalizeJSON returns a JSON document normalized and indented; other
// data comes back unchanged.
func normalizeJSON(b []byte) []byte {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil || dec.More() {
		return b
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(normalizeValue(v))
	return out.Bytes()
}

// normalizeSSE renders a stream with normalized, compact JSON data.
func normalizeSSE(b []byte) []byte {
	var out []byte
	for _, ev := range parseSSE(b) {
		var buf bytes.Buffer
		if json.Compact(&buf, normalizeJSON(ev.Data)) == nil {
			ev.Data = buf.Bytes()
		}
		out = AppendSSE(out, ev)
	}
	return out
}

// normalizeOutput normalizes a reply that is a JSON document or a stream.
func normalizeOutput(b []byte) []byte {
	if bytes.HasPrefix(bytes.TrimSpace(b), []byte("{")) {
		return normalizeJSON(b)
	}
	return normalizeSSE(b)
}

func checkJSON(t *testing.T, dir, name string, got []byte) {
	t.Helper()
	if got != nil {
		got = normalizeJSON(got)
	}
	checkFile(t, dir, name, got, normalizeJSON)
}

func checkSSE(t *testing.T, dir, name string, got []byte) {
	t.Helper()
	checkFile(t, dir, name, normalizeSSE(got), normalizeSSE)
}

func checkText(t *testing.T, dir, name, got string) {
	t.Helper()
	var b []byte
	if got != "" {
		b = []byte(got + "\n")
	}
	checkFile(t, dir, name, b, func(b []byte) []byte { return b })
}

// checkFile compares got with dir/name (after norm), or rewrites the file
// under -update; a nil got means the file must not exist.
func checkFile(t *testing.T, dir, name string, got []byte, norm func([]byte) []byte) {
	t.Helper()
	path := filepath.Join(dir, name)
	if *update {
		if got == nil {
			_ = os.Remove(path)
			return
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	switch {
	case err != nil && got == nil:
	case err != nil:
		t.Errorf("%s missing (run with -update and review):\n%s", path, got)
	case got == nil:
		t.Errorf("%s exists but nothing was produced", path)
	case !bytes.Equal(norm(want), got):
		t.Errorf("%s differs:\ngot:\n%s\nwant:\n%s", path, got, norm(want))
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
