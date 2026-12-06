package codex

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// TestDumpFingerprintCandidate writes the relays this plugin builds for the
// golden-sample scenarios ws-direct and http-direct (a prewarm then a turn of
// the official Codex CLI, model gpt-5.5) as JSON files into
// $FPCAPTURE_CANDIDATE_DIR, for next/tools/fpcapture/golden/candidate.sh to
// send through the core's transport bridge and the helper. It is skipped
// without that variable.
func TestDumpFingerprintCandidate(t *testing.T) {
	dir := os.Getenv("FPCAPTURE_CANDIDATE_DIR")
	if dir == "" {
		t.Skip("FPCAPTURE_CANDIDATE_DIR not set")
	}
	b64 := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	claims := `{"https://api.openai.com/auth":{"chatgpt_plan_type":"plus","chatgpt_account_id":"00000000-0000-4000-8000-000000000001"},"exp":4102444800}`
	jwt := b64(`{"alg":"RS256","typ":"JWT"}`) + "." + b64(claims) + ".c2ln"
	creds := `{"access_token":"` + jwt + `","refresh_token":"rt-fpcapture","chatgpt_account_id":"00000000-0000-4000-8000-000000000001"}`

	const (
		sid   = "019bfe9b-0000-7000-8000-000000000001"
		turn  = "019bfe9b-0000-7000-8000-0000000000aa"
		input = `[{"type":"message","role":"developer","content":[{"type":"input_text","text":"be brief"}]},` +
			`{"type":"message","role":"user","content":[{"type":"input_text","text":"Reply with one word."}]}]`
		rest = `"input":` + input + `,"tools":[],"tool_choice":"auto","parallel_tool_calls":true,` +
			`"reasoning":{"effort":"medium","summary":"auto"},"store":false,"include":["reasoning.encrypted_content"],` +
			`"prompt_cache_key":"` + sid + `","text":{"verbosity":"low"}`
		meta = `"client_metadata":{"session_id":"` + sid + `","thread_id":"` + sid + `","turn_id":"` + turn + `",` +
			`"x-codex-window-id":"` + sid + `:0","x-codex-installation-id":"client-install"}`
	)
	inbound := map[string]string{"session-id": sid, "thread-id": sid, "x-client-request-id": sid, "x-codex-window-id": sid + ":0"}
	build := func(protocol, body string) *pluginv1.UpstreamRequest {
		in := execRequest(TypeDevice, protocol, body)
		in.Meta.Model = "gpt-5.5"
		in.Meta.Stream = protocol == ProtocolResponses
		in.Account = account(TypeDevice, creds)
		in.InboundHeaders = inbound
		return relayed(t, startExecuting(t, DefaultEndpoints), in)
	}
	write := func(name string, v any) {
		raw, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	type relay struct {
		URL      string            `json:"url"`
		Headers  map[string]string `json:"headers"`
		Messages []string          `json:"messages"`
	}
	prewarm := build(ProtocolResponsesWS, `{"type":"response.create","model":"gpt-5.5","stream":true,`+rest+`,"generate":false,`+meta+`}`)
	main := build(ProtocolResponsesWS, `{"type":"response.create","model":"gpt-5.5","stream":true,`+rest+`,`+meta+`}`)
	write("ws-direct.json", relay{URL: prewarm.GetUrl(), Headers: prewarm.GetHeaders(), Messages: []string{string(prewarm.GetBody()), string(main.GetBody())}})
	h := build(ProtocolResponses, `{"model":"gpt-5.5","stream":true,`+rest+`,`+meta+`}`)
	write("http-direct.json", relay{URL: h.GetUrl(), Headers: h.GetHeaders(), Messages: []string{string(h.GetBody())}})
}
