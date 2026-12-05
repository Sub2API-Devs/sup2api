// Command convert-record records real upstream replies for the conversion
// golden samples and checks converted requests against real upstreams
// (docs/CONVERT-MATRIX.md §10.1). It is run by hand against test accounts,
// never in CI.
//
// Recording (default): for every <recorded>/<protocol>/<case>.request.json
// it sends the request natively to the protocol's built-in endpoints, one
// of each stream mode (recordEndpoints), and writes <case>.response.json
// and <case>.stream.sse, with ids, signatures and encrypted state replaced
// by fixed fakes. error_midstream samples are hand-made and skipped.
//
//	go run ./cmd/convert-record [-protocol anthropic.messages] [-case tools]
//
// Live check: every golden sample of a pair is converted and sent to the
// upstream; the reply must be 2xx and convert completely.
//
//	go run ./cmd/convert-record -live openai.chat~anthropic.messages [-case tools_call]
//
// Upstreams come from the environment, per family: CONVERT_RECORD_OPENAI_KEY,
// CONVERT_RECORD_ANTHROPIC_KEY, CONVERT_RECORD_GEMINI_KEY and the optional
// CONVERT_RECORD_<FAMILY>_BASE_URL (official endpoints by default).
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/platforms"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

func main() {
	testdata := flag.String("testdata", "internal/gateway/convert/testdata", "the convert package's testdata directory (the golden samples)")
	recorded := flag.String("recorded", "../sdk/irconv/canon/testdata/recorded", "the directory of the recorded upstream replies")
	protocol := flag.String("protocol", "", "record only this upstream protocol")
	only := flag.String("case", "", "only this case")
	live := flag.String("live", "", "check the golden samples of <from>~<to> against the real upstream")
	timeout := flag.Duration("timeout", 5*time.Minute, "timeout per request")
	flag.Parse()
	run := func(ctx context.Context, f func(context.Context) error) error {
		ctx, cancel := context.WithTimeout(ctx, *timeout)
		defer cancel()
		return f(ctx)
	}
	var failed bool
	report := func(name string, err error) {
		if err != nil {
			failed = true
			log.Printf("FAIL %s: %v", name, err)
			return
		}
		log.Printf("ok   %s", name)
	}
	if *live != "" {
		for _, dir := range cases(filepath.Join(*testdata, "golden", *live, "*"), *only) {
			report(dir, run(context.Background(), func(ctx context.Context) error { return checkLive(ctx, *live, dir) }))
		}
	} else {
		pattern := filepath.Join(*recorded, or(*protocol, "*"), or(*only, "*")+".request.json")
		for _, req := range cases(pattern, "") {
			if strings.HasPrefix(filepath.Base(req), "error_midstream.") {
				continue
			}
			report(req, run(context.Background(), func(ctx context.Context) error { return record(ctx, req) }))
		}
	}
	if failed {
		os.Exit(1)
	}
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// cases lists the paths matching pattern, only the one named only when set.
func cases(pattern, only string) []string {
	paths, err := filepath.Glob(pattern)
	if err != nil {
		log.Fatal(err)
	}
	var out []string
	for _, p := range paths {
		if only == "" || filepath.Base(p) == only {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		log.Fatalf("nothing matches %s", pattern)
	}
	return out
}

// record sends one recorded request natively and writes its replies: a
// JSON reply and a stream, each from the endpoint of its stream mode.
func record(ctx context.Context, reqPath string) error {
	protocol := filepath.Base(filepath.Dir(reqPath))
	body, err := os.ReadFile(reqPath)
	if err != nil {
		return err
	}
	base := strings.TrimSuffix(reqPath, ".request.json")
	endpoints := recordEndpoints(protocol)
	if len(endpoints) == 0 {
		return fmt.Errorf("no built-in endpoint of %s", protocol)
	}
	for stream, ep := range endpoints {
		u, err := upstreamFor(ep, modelOf(body, ""))
		if err != nil {
			return err
		}
		reply, err := u.send(ctx, withStream(ep, body, stream))
		if err != nil {
			return err
		}
		out, name := sanitizeJSON(reply), base+".response.json"
		if stream {
			out, name = sanitizeSSE(reply), base+".stream.sse"
		}
		if err := os.WriteFile(name, out, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// recordEndpoints are the built-in endpoints a protocol's replies are
// recorded from, by stream mode: the first taking the mode
// (canon.FirstEndpoint), for a protocol whose request says whether it
// streams its first, in both modes.
func recordEndpoints(protocol string) map[bool]manifest.Endpoint {
	out := map[bool]manifest.Endpoint{}
	for _, stream := range []bool{false, true} {
		if ep, ok := platforms.Endpoint(canon.PlatformOf(protocol), canon.FirstEndpoint(protocol, stream)); ok {
			out[stream] = ep
		}
	}
	return out
}

// withStream sets the request's stream member, for an endpoint whose
// request says it (Gemini's endpoint does).
func withStream(ep manifest.Endpoint, body []byte, stream bool) []byte {
	protocol := ep.Protocol
	if ep.Request.StreamPath == "" {
		return body
	}
	var m map[string]any
	if json.Unmarshal(body, &m) != nil {
		return body
	}
	m["stream"] = stream
	if !stream || protocol != "openai.chat" {
		delete(m, "stream_options")
	}
	out, _ := json.Marshal(m)
	return out
}

func modelOf(body []byte, def string) string {
	var m struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(body, &m)
	return or(m.Model, def)
}

// goldenSpec is the part of a golden case.json the live check needs.
type goldenSpec struct {
	ClientEndpoint   string `json:"client_endpoint"`
	UpstreamEndpoint string `json:"upstream_endpoint"`
	Options          struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	} `json:"options"`
}

// checkLive converts a golden sample's request, sends it to the real
// upstream and converts the reply back.
func checkLive(ctx context.Context, pair, dir string) error {
	from, to, _ := strings.Cut(pair, "~")
	conv, ok := convert.Default().Resolve(from, to)
	if !ok {
		return fmt.Errorf("no converter %s", pair)
	}
	in, spec, ep, err := loadLive(dir, to)
	if err != nil {
		return err
	}
	model := or(spec.Options.Model, modelOf(in, ""))
	bound, out, err := conv.Prepare(in, spec.options(ctx, model))
	if err != nil {
		return fmt.Errorf("prepare: %w", err)
	}
	u, err := upstreamFor(ep, modelOf(out, model))
	if err != nil {
		return err
	}
	reply, err := u.send(ctx, out)
	if err != nil {
		return err
	}
	return convertReply(bound, reply, canon.EndpointStream(to, ep.ID, spec.Options.Stream))
}

// loadLive reads what the live check of a golden sample of a pair to the
// upstream protocol to needs: the client request, case.json and the
// upstream endpoint it names.
func loadLive(dir, to string) ([]byte, goldenSpec, manifest.Endpoint, error) {
	in, err := os.ReadFile(filepath.Join(dir, "in.request.json"))
	if err != nil {
		return nil, goldenSpec{}, manifest.Endpoint{}, err
	}
	spec, err := loadSpec(dir)
	if err != nil {
		return nil, spec, manifest.Endpoint{}, err
	}
	ep, ok := platforms.Endpoint(canon.PlatformOf(to), spec.UpstreamEndpoint)
	if !ok {
		return nil, spec, ep, fmt.Errorf("no upstream endpoint %q of %s", spec.UpstreamEndpoint, to)
	}
	return in, spec, ep, nil
}

// loadSpec reads a golden sample's case.json, empty when it has none.
func loadSpec(dir string) (goldenSpec, error) {
	var spec goldenSpec
	raw, err := os.ReadFile(filepath.Join(dir, "case.json"))
	if err != nil {
		return spec, nil
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		return spec, fmt.Errorf("case.json: %w", err)
	}
	return spec, nil
}

// options are the conversion options of a golden sample.
func (spec goldenSpec) options(ctx context.Context, model string) convert.Options {
	return convert.Options{Ctx: ctx, Model: model, Stream: spec.Options.Stream,
		ClientEndpoint: spec.ClientEndpoint, UpstreamEndpoint: spec.UpstreamEndpoint,
		Fetch: fetchMedia, ClaudeDefaultMaxTokens: func(string) int { return 8192 }}
}

// convertReply converts an upstream reply, whole or a stream, with a
// bound converter.
func convertReply(bound convert.Converter, reply []byte, stream bool) error {
	if !stream {
		_, err := bound.Response(reply)
		return err
	}
	sc := bound.NewStream()
	for _, ev := range splitSSE(reply) {
		if _, err := sc.Event(ev); err != nil {
			return err
		}
	}
	_, err := sc.Flush()
	return err
}
