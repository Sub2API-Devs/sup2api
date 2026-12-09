package check

import (
	"slices"
	"strconv"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

// codexLike is a manifest of an account type serving the Responses
// endpoints of the built-in openai platform, as the codex plugin's does.
func codexLike(change func(m *manifest.Manifest, at *manifest.AccountType, ap *manifest.AccountPlatform)) *manifest.Manifest {
	m := minimal()
	m.Capabilities = []manifest.Capability{{ID: manifest.CapPlatformAdapter}, {ID: manifest.CapPlatformWebSocket}}
	m.HostPermissions = []manifest.HostPermission{{ID: "platform.register"}}
	m.AccountTypes = []manifest.AccountType{{
		ID: "oauth", Label: manifest.LocalizedText{"en": "OAuth"}, Form: keyForm(m), UpstreamFields: []string{},
		Platforms: []manifest.AccountPlatform{{Platform: "openai", Endpoints: []string{"responses", "responses_websocket"}, Answer: manifest.AnswerPassthrough}},
	}}
	if change != nil {
		change(m, &m.AccountTypes[0], &m.AccountTypes[0].Platforms[0])
	}
	return m
}

// problems are the errors and warnings of a manifest as "field code".
func problems(m *manifest.Manifest, opt ValidateOptions) (errs, warns []string) {
	fields, _ := Fields(Validate(m, map[string][]byte{}, opt))
	for _, f := range fields {
		errs = append(errs, f.Field+" "+f.Code)
	}
	for _, f := range Warnings(m, map[string][]byte{}, opt) {
		warns = append(warns, f.Field+" "+f.Code)
	}
	return errs, warns
}

// Every rule of the answer, suggested protocol and converter declarations
// (design §D.4), by its code.
func TestAnswerAndConverterRules(t *testing.T) {
	type (
		M  = manifest.Manifest
		AT = manifest.AccountType
		AP = manifest.AccountPlatform
	)
	answers := manifest.Capability{ID: manifest.CapPlatformAnswer}
	converts := manifest.Capability{ID: manifest.CapPlatformConverter}
	acme := manifest.Platform{ID: "acme", Endpoints: []manifest.Endpoint{{ID: "chat", Protocol: "acme.chat", Kind: manifest.EndpointKindProxy}}}
	others := []PlatformOwner{{PluginID: "acme", ID: acme.ID, Endpoints: acme.Endpoints}}
	const (
		ap0 = "accountTypes[0].platforms[0]"
		at0 = "accountTypes[0]"
	)
	for _, tc := range []struct {
		name    string
		change  func(m *M, at *AT, ap *AP)
		tooling bool
		errs    []string
		warns   []string
	}{
		{name: "passthrough"},
		{name: "answer missing", change: func(m *M, at *AT, ap *AP) { ap.Answer = "" }, errs: []string{ap0 + ".answer outdated_contract"}},
		{name: "answer unknown", change: func(m *M, at *AT, ap *AP) { ap.Answer = "relay" }, errs: []string{ap0 + ".answer answer_required"}},
		{name: "answer by endpoint unknown value", change: func(m *M, at *AT, ap *AP) {
			ap.AnswerByEndpoint = map[string]string{"responses": "relay"}
		}, errs: []string{ap0 + ".answerByEndpoint.responses answer_required"}},
		{name: "answer by endpoint outside the subset", change: func(m *M, at *AT, ap *AP) {
			ap.AnswerByEndpoint = map[string]string{"chat_completions": manifest.AnswerPassthrough}
		}, errs: []string{ap0 + ".answerByEndpoint.chat_completions unknown_endpoint"}},
		{name: "plugin answers one endpoint", change: func(m *M, at *AT, ap *AP) {
			m.Capabilities = append(m.Capabilities, answers)
			ap.AnswerByEndpoint = map[string]string{"responses": manifest.AnswerPlugin}
			ap.AnswerHeaders = []string{"x-request-id", "retry-after"}
		}},
		{name: "plugin answers without the capability", change: func(m *M, at *AT, ap *AP) {
			ap.Endpoints, ap.Answer = []string{"responses"}, manifest.AnswerPlugin
		}, errs: []string{ap0 + ".answer answer_capability"}},
		{name: "plugin answers a websocket endpoint", change: func(m *M, at *AT, ap *AP) {
			m.Capabilities, ap.Answer = append(m.Capabilities, answers), manifest.AnswerPlugin
		}, errs: []string{ap0 + ".answer answer_websocket"}},
		{name: "plugin answers a websocket endpoint by its id", change: func(m *M, at *AT, ap *AP) {
			m.Capabilities = append(m.Capabilities, answers)
			ap.AnswerByEndpoint = map[string]string{"responses_websocket": manifest.AnswerPlugin}
		}, errs: []string{ap0 + ".answerByEndpoint.responses_websocket answer_websocket"}},
		{name: "plugin answers, the websocket endpoint relayed", change: func(m *M, at *AT, ap *AP) {
			m.Capabilities, ap.Answer = append(m.Capabilities, answers), manifest.AnswerPlugin
			ap.AnswerByEndpoint = map[string]string{"responses_websocket": manifest.AnswerPassthrough}
		}},
		{name: "answer headers of the transport", change: func(m *M, at *AT, ap *AP) {
			ap.AnswerHeaders = []string{"x-ok", "content-length", "Content-Type", "content-type", "x-ok", "bad name"}
		}, errs: []string{ap0 + ".answerHeaders[1] answer_headers", ap0 + ".answerHeaders[2] answer_headers", ap0 + ".answerHeaders[3] answer_headers",
			ap0 + ".answerHeaders[4] answer_headers", ap0 + ".answerHeaders[5] answer_headers"}},

		{name: "suggested protocols with options", change: func(m *M, at *AT, ap *AP) {
			at.SuggestedProtocols = []string{"openai.chat", "openai.images", "anthropic.messages"}
			at.ConversionOptions = map[string]map[string]string{"openai.images": {"model": "gpt-6-luna"}}
		}},
		{name: "suggested protocol problems", change: func(m *M, at *AT, ap *AP) {
			at.SuggestedProtocols = []string{"openai.chat", "openai.chat", "openai.responses", "openai.responses_ws", "anthropic.count_tokens", "Not A Protocol"}
		}, errs: []string{at0 + ".suggestedProtocols[1] suggested_protocol", at0 + ".suggestedProtocols[2] suggested_protocol", at0 + ".suggestedProtocols[3] suggested_protocol",
			at0 + ".suggestedProtocols[4] suggested_protocol", at0 + ".suggestedProtocols[5] suggested_protocol"}},
		{name: "suggested form sibling of a declared protocol", change: func(m *M, at *AT, ap *AP) {
			// Served by the form conversion with the declared one (CONTRACTS §155).
			at.Platforms = append(at.Platforms, manifest.AccountPlatform{Platform: "gemini", Endpoints: []string{"stream_generate_content"}, Answer: manifest.AnswerPassthrough})
			at.SuggestedProtocols = []string{"gemini.generate"}
		}, errs: []string{at0 + ".suggestedProtocols[0] suggested_protocol"}},
		{name: "suggested WebSocket protocol", change: func(m *M, at *AT, ap *AP) {
			// Its turns reach a type without the WebSocket endpoint over HTTP.
			ap.Endpoints = []string{"responses"}
			at.SuggestedProtocols = []string{"openai.responses_ws"}
		}},
		{name: "suggested protocol of another plugin", change: func(m *M, at *AT, ap *AP) { at.SuggestedProtocols = []string{"acme.chat"} },
			warns: []string{at0 + ".suggestedProtocols[0] suggested_unserved"}},
		{name: "suggested protocol of a plugin not installed, offline", tooling: true,
			change: func(m *M, at *AT, ap *AP) { at.SuggestedProtocols = []string{"later.chat"} }},
		{name: "suggested model protocols", change: func(m *M, at *AT, ap *AP) {
			// The options of a protocol only a model rule lists.
			at.SuggestedProtocols = []string{"openai.chat"}
			at.SuggestedModelProtocols = []manifest.ModelProtocolRule{
				{Models: []string{"gpt-image-2"}, Protocols: []string{"openai.images"}},
				{Models: []string{"gpt-6", "gpt-6-mini"}, Protocols: []string{"openai.responses", "anthropic.messages", "openai.responses_ws"}},
			}
			at.ConversionOptions = map[string]map[string]string{"openai.images": {"model": "gpt-6-luna"}}
		}},
		{name: "suggested model protocol problems", change: func(m *M, at *AT, ap *AP) {
			at.SuggestedModelProtocols = []manifest.ModelProtocolRule{
				{Models: []string{"*", "gpt-6*", "gpt-6"}, Protocols: []string{"openai.chat", "openai.chat", "anthropic.count_tokens", "Not A Protocol"}},
				{Models: []string{"gpt-6"}, Protocols: []string{}},
				{Protocols: []string{"acme.chat"}},
			}
		}, errs: []string{at0 + ".suggestedModelProtocols[0].models[0] suggested_model_protocols", at0 + ".suggestedModelProtocols[0].models[1] suggested_model_protocols",
			at0 + ".suggestedModelProtocols[0].protocols[1] suggested_model_protocols", at0 + ".suggestedModelProtocols[0].protocols[2] suggested_model_protocols",
			at0 + ".suggestedModelProtocols[0].protocols[3] suggested_model_protocols", at0 + ".suggestedModelProtocols[1].models[0] suggested_model_protocols",
			at0 + ".suggestedModelProtocols[1].protocols suggested_model_protocols", at0 + ".suggestedModelProtocols[2].models suggested_model_protocols"},
			warns: []string{at0 + ".suggestedModelProtocols[2].protocols[0] suggested_unserved"}},
		{name: "too many suggested model protocols", change: func(m *M, at *AT, ap *AP) {
			for i := range manifest.MaxSuggestedModelProtocols + 1 {
				at.SuggestedModelProtocols = append(at.SuggestedModelProtocols, manifest.ModelProtocolRule{Models: []string{"m-" + strconv.Itoa(i)}, Protocols: []string{"openai.chat"}})
			}
		}, errs: []string{at0 + ".suggestedModelProtocols suggested_model_protocols"}},
		{name: "conversion options problems", change: func(m *M, at *AT, ap *AP) {
			at.SuggestedProtocols = []string{"openai.images"}
			at.ConversionOptions = map[string]map[string]string{"openai.images": {"model": "gpt-6*", "size": "1024"}, "openai.chat": {"model": "gpt-6"}}
		}, errs: []string{at0 + ".conversionOptions.openai.chat conversion_options", at0 + ".conversionOptions.openai.images.model conversion_options",
			at0 + ".conversionOptions.openai.images.size conversion_options"}},

		{name: "converter of an own protocol", change: func(m *M, at *AT, ap *AP) {
			m.Capabilities = append(m.Capabilities, converts)
			m.HostPermissions = append(m.HostPermissions, manifest.HostPermission{ID: "gateway.endpoint"})
			m.Platforms = []manifest.Platform{validPlatform()}
			m.Converters = []manifest.Converter{{Protocol: m.Platforms[0].Endpoints[0].Protocol, Inbound: true, Outbound: true, Grade: manifest.ConverterGradeGood,
				SignatureFamilies: []string{"anthropic"}, BuildHeaders: []string{"x-video"}, PassHeaders: []string{"x-client"}}}
		}},
		{name: "converter without the capability", change: func(m *M, at *AT, ap *AP) {
			m.Converters = []manifest.Converter{{Protocol: "openai.chat", Inbound: true}}
		}, errs: []string{"converters converter_capability"}, warns: []string{"converters[0].protocol converter_duplicate"}},
		{name: "converters of protocols of others", change: func(m *M, at *AT, ap *AP) {
			m.Capabilities = append(m.Capabilities, converts)
			m.Converters = []manifest.Converter{{Protocol: "openai.chat", Inbound: true}, {Protocol: "acme.chat", Outbound: true}}
		}, warns: []string{"converters[0].protocol converter_duplicate", "converters[1].protocol converter_duplicate"}},
		{name: "converter problems", change: func(m *M, at *AT, ap *AP) {
			m.Capabilities = append(m.Capabilities, converts)
			m.Converters = []manifest.Converter{
				{Protocol: "Not A Protocol", Inbound: true},
				{Protocol: "openai.responses_ws", Inbound: true},
				{Protocol: "acme.chat"},
				{Protocol: "acme.chat", Inbound: true, Grade: "best", SignatureFamilies: []string{"gemini", "Gemini", "gemini"}},
			}
		}, errs: []string{"converters[0].protocol converter_protocol", "converters[1].protocol converter_protocol", "converters[2] converter_protocol",
			"converters[3].protocol converter_protocol", "converters[3].grade converter_grade",
			"converters[3].signatureFamilies[1] converter_signature_families", "converters[3].signatureFamilies[2] converter_signature_families"},
			warns: []string{"converters[2].protocol converter_duplicate"}},
		{name: "converters of token counting protocols", change: func(m *M, at *AT, ap *AP) {
			m.Capabilities = append(m.Capabilities, converts)
			m.Converters = []manifest.Converter{{Protocol: "anthropic.count_tokens", Inbound: true, Outbound: true}, {Protocol: "gemini.count_tokens", Outbound: true}}
		}, warns: []string{"converters[0].protocol converter_duplicate", "converters[1].protocol converter_duplicate"}},
		{name: "converter of a plugin not installed, offline", tooling: true, change: func(m *M, at *AT, ap *AP) {
			m.Capabilities = append(m.Capabilities, converts)
			m.Converters = []manifest.Converter{{Protocol: "later.chat", Inbound: true}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt := ValidateOptions{Tooling: true, Convertible: func(from, to string) bool { return from != "acme.chat" }}
			if !tc.tooling {
				opt.OtherPlatforms = others
			}
			// Tooling spares the cases hostCompat and the built files. The
			// offline cases know no other plugin, the others know acme.
			errs, warns := problems(codexLike(tc.change), opt)
			if !slices.Equal(errs, tc.errs) {
				t.Errorf("errors:\n got %q\nwant %q", errs, tc.errs)
			}
			if !slices.Equal(warns, tc.warns) {
				t.Errorf("warnings:\n got %q\nwant %q", warns, tc.warns)
			}
		})
	}
}

// A protocol nobody declares is an error once the host knows every
// installed plugin; only offline tooling lets it pass.
func TestUnknownProtocolsOnTheHost(t *testing.T) {
	m := codexLike(func(m *manifest.Manifest, at *manifest.AccountType, ap *manifest.AccountPlatform) {
		at.SuggestedProtocols = []string{"later.chat"}
	})
	m.Capabilities = append(m.Capabilities, manifest.Capability{ID: manifest.CapPlatformConverter})
	m.Converters = []manifest.Converter{{Protocol: "later.chat", Inbound: true}}
	v := &validator{m: m, perms: map[string]*manifest.HostPermission{}}
	v.suggestedProtocols("accountTypes[0]", m.AccountTypes[0], nil)
	v.converters()
	if len(v.errs) != 2 || v.errs[0].Code != "suggested_protocol" || v.errs[1].Code != "converter_protocol" {
		t.Fatalf("errors = %+v", v.errs)
	}
}

// A package whose account platform entry has no answer was built for the
// contract before protocol 3: the one message for outdated packages.
func TestMissingAnswerIsAnOutdatedPackage(t *testing.T) {
	m := controlsManifest(nil)
	m.AccountTypes[0].Platforms[0].Answer = ""
	files := controlFiles(t, m, func(map[string]any) {})
	if _, outdated := OutdatedPackage(m, files["manifest.json"], "0.2.0"); !outdated {
		t.Fatal("a manifest without answer is not taken as an outdated package")
	}
}

func TestAnswerOf(t *testing.T) {
	ap := manifest.AccountPlatform{Answer: manifest.AnswerPassthrough, AnswerByEndpoint: map[string]string{"converse": manifest.AnswerPlugin}}
	if ap.AnswerOf("messages") != manifest.AnswerPassthrough || ap.AnswerOf("converse") != manifest.AnswerPlugin || !ap.PluginAnswers() ||
		(manifest.AccountPlatform{Answer: manifest.AnswerPassthrough}).PluginAnswers() || !(manifest.AccountPlatform{Answer: manifest.AnswerPlugin}).PluginAnswers() {
		t.Fatal("AnswerOf / PluginAnswers")
	}
}
