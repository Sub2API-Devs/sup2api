package wiredisguise

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine/persona"
)

func TestPartialEncryptedFunctionArgsMediaPayloadAndEmptiedUserDeveloperDrop(t *testing.T) {
	nowMs := time.Date(2026, 12, 28, 15, 0, 0, 0, time.UTC).UnixMilli()
	agent := persona.ResolveAgent("", "", false, "", "")
	auth := HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct"}

	trustedArgFernet := "gAAAAABnPARTIAL_OK__1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	foreignArgFernet := "gAAAAABnPARTIAL_BAD_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	trustedTopUserFernet := "gAAAAABnUSER_TOP_OK_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	foreignPartFernet := "gAAAAABnPART_BAD____1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"

	mixedArgsJSON := fmt.Sprintf(`{"trusted_msg":%q,"foreign_msg":%q,"plain":"keep-me"}`, trustedArgFernet, foreignArgFernet)
	req := []byte(fmt.Sprintf(`{
		"model": "gpt-6.3-astra",
		"input": [
			{"type": "message", "role": "developer", "content": [{"type": "encrypted_content", "encrypted_content": %q}]},
			{"type": "message", "role": "user", "content": [{"type": "encrypted_content", "encrypted_content": %q}]},
			{"type": "message", "role": "user", "encrypted_content": %q, "content": [{"type": "encrypted_content", "encrypted_content": %q}]},
			{"type": "message", "role": "assistant", "content": [
				{"type": "refusal", "refusal": "policy refusal", "encrypted_content": %q},
				{"type": "input_file", "file_data": "ZGF0YQ==", "encrypted_content": %q},
				{"type": "input_file", "file_url": "https://example.com/a.pdf", "encrypted_content": %q},
				{"type": "input_audio", "input_audio": {"data": "YXVkaW8=", "format": "wav"}, "encrypted_content": %q}
			]},
			{"type": "function_call", "id": "fc_partial_1", "call_id": "call_Partial01", "name": "send_message", "arguments": %q, "encrypted_function_args": ["trusted_msg", "foreign_msg"]},
			{"type": "function_call_output", "call_id": "call_Partial01", "output": "delivered"},
			{"type": "message", "role": "user", "content": "final prompt"}
		]
	}`,
		foreignPartFernet,
		foreignPartFernet,
		trustedTopUserFernet, foreignPartFernet,
		foreignPartFernet, foreignPartFernet, foreignPartFernet, foreignPartFernet,
		mixedArgsJSON,
	))

	env, err := InspectInbound(req, nil, InspectOptions{ApiKeyID: 9, EmulateClient: true, NowMs: nowMs})
	if err != nil {
		t.Fatalf("InspectInbound: %v", err)
	}
	ids := DeriveBaseIdentity(42, 9, "11111111-1111-4111-8111-111111111111", "seatbelt", true, env, nowMs)
	ids.ReasoningCacheChecked = true
	ids.ReasoningIDsByEncHash = map[string]string{
		codexprim.ShortSHA256Hex(trustedArgFernet, 16):     "",
		codexprim.ShortSHA256Hex(trustedTopUserFernet, 16): "",
	}

	sh, err := ShapeRequest(req, env, ids, agent, ShapeOptions{Auth: auth, NowMs: nowMs})
	if err != nil {
		t.Fatalf("ShapeRequest: %v", err)
	}
	outStr := string(sh.Body)
	for _, forbidden := range []string{foreignArgFernet, foreignPartFernet, "fc_partial_1"} {
		if strings.Contains(outStr, forbidden) {
			t.Fatalf("shaped body leaked untrusted token/id %q:\n%s", forbidden, outStr)
		}
	}

	g := gjson.ParseBytes(sh.Body)
	var fcItem, asstItem gjson.Result
	keptTopUserFound := false
	for _, it := range g.Get("input").Array() {
		typ := it.Get("type").Str
		role := it.Get("role").Str
		if (typ == "message" || typ == "") && (role == "user" || role == "developer") {
			if it.Get("encrypted_content").Str == trustedTopUserFernet {
				keptTopUserFound = true
				continue
			}
			if it.Get("content").IsArray() && len(it.Get("content").Array()) == 0 {
				t.Fatalf("emptied %s message without top-level encrypted_content must be dropped, got: %s", role, it.Raw)
			}
		}
		if typ == "message" && role == "assistant" {
			asstItem = it
		}
		if typ == "function_call" && it.Get("call_id").Str == "call_Partial01" {
			fcItem = it
		}
	}

	if !keptTopUserFound {
		t.Fatalf("expected user message with trusted top-level encrypted_content to survive:\n%s", outStr)
	}
	if !asstItem.Exists() || len(asstItem.Get("content").Array()) != 4 {
		t.Fatalf("expected all 4 refusal/file_data/file_url/input_audio parts to survive without encrypted_content, got: %s", asstItem.Raw)
	}
	for i, p := range asstItem.Get("content").Array() {
		if p.Get("encrypted_content").Exists() {
			t.Fatalf("assistant part[%d] retained untrusted encrypted_content: %s", i, p.Raw)
		}
	}

	if !fcItem.Exists() {
		t.Fatalf("missing call_Partial01 function_call in shaped body:\n%s", outStr)
	}
	var gotEFA []string
	for _, el := range fcItem.Get("encrypted_function_args").Array() {
		gotEFA = append(gotEFA, el.Str)
	}
	if !slices.Equal(gotEFA, []string{"trusted_msg"}) {
		t.Fatalf("partial encrypted_function_args = %v, want [trusted_msg] (item=%s)", gotEFA, fcItem.Raw)
	}
	argsParsed := gjson.Parse(fcItem.Get("arguments").Str)
	if argsParsed.Get("trusted_msg").Str != trustedArgFernet ||
		argsParsed.Get("foreign_msg").Str != "" ||
		argsParsed.Get("plain").Str != "keep-me" {
		t.Fatalf("partial arguments scrub mismatch: %s", fcItem.Get("arguments").Str)
	}
}
