package check

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/platforms"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

// accountAnswer validates accountTypes[].platforms[].answer, answerByEndpoint
// and answerHeaders: who is answerable for the answers of the protocols the
// type declares (manifest.AccountPlatform.Answer). An entry without answer is
// what a package of the contract before protocol 3 looks like
// (CodeOutdatedContract). Offline packaging that cannot resolve an external
// platform checks the values only; the install check resolves it.
func (v *validator) accountAnswer(field string, ap manifest.AccountPlatform, own *manifest.Platform) {
	switch ap.Answer {
	case "":
		v.add(field+".answer", CodeOutdatedContract, "answer is required: %q when the upstream's answer is the declared protocol as it is, %q when the plugin writes it", manifest.AnswerPassthrough, manifest.AnswerPlugin)
	case manifest.AnswerPassthrough, manifest.AnswerPlugin:
	default:
		v.add(field+".answer", "answer_required", "answer %q must be %q or %q", ap.Answer, manifest.AnswerPassthrough, manifest.AnswerPlugin)
	}
	p := v.referencedPlatform(ap.Platform, own)
	for _, id := range sortedKeys(ap.AnswerByEndpoint) {
		f := field + ".answerByEndpoint." + id
		switch answer := ap.AnswerByEndpoint[id]; {
		case answer != manifest.AnswerPassthrough && answer != manifest.AnswerPlugin:
			v.add(f, "answer_required", "answer %q must be %q or %q", answer, manifest.AnswerPassthrough, manifest.AnswerPlugin)
		case p != nil && (!ap.SupportsEndpoint(id) || !slices.ContainsFunc(p.Endpoints, func(e manifest.Endpoint) bool { return e.ID == id })):
			v.add(f, "unknown_endpoint", "endpoint %q is not an endpoint of platform %q this account type serves", id, ap.Platform)
		}
	}
	if ap.PluginAnswers() {
		if !v.hasCap(manifest.CapPlatformAnswer) {
			v.add(field+".answer", "answer_capability", "an answer the plugin writes requires capability %q (PlatformService.ExecuteStream)", manifest.CapPlatformAnswer)
		}
		v.answerWebSocket(field, ap, p)
	}
	for i, name := range ap.AnswerHeaders {
		if why := answerHeaderProblem(name, ap.AnswerHeaders[:i]); why != "" {
			v.add(fmt.Sprintf("%s.answerHeaders[%d]", field, i), "answer_headers", "header %q %s", name, why)
		}
	}
}

// answerWebSocket rejects a WebSocket endpoint the plugin answers for:
// protocol 3.0 relays WebSocket turns only.
func (v *validator) answerWebSocket(field string, ap manifest.AccountPlatform, p *manifest.Platform) {
	if p == nil {
		return
	}
	for _, e := range p.Endpoints {
		if !e.WebSocket() || !ap.SupportsEndpoint(e.ID) || ap.AnswerOf(e.ID) != manifest.AnswerPlugin {
			continue
		}
		f := field + ".answer"
		if _, ok := ap.AnswerByEndpoint[e.ID]; ok {
			f = field + ".answerByEndpoint." + e.ID
		}
		v.add(f, "answer_websocket", "endpoint %q is a WebSocket endpoint, whose answers are relayed: declare it %q in answerByEndpoint", e.ID, manifest.AnswerPassthrough)
	}
}

// answerHeaderProblem is why name cannot be an answer header ("" when it
// can): the transport's headers are the host's, as on a relayed request
// (protocol.CheckRelayHeaders), and so is the content type, which the answer
// head states by itself. earlier are the names listed before it.
func answerHeaderProblem(name string, earlier []string) string {
	switch {
	case name == "" || name != strings.ToLower(name) || !protocol.ValidHeader(name, ""):
		return "must be a lower-case header name"
	case protocol.RelayTransportHeaders[name] || name == "content-type":
		return "belongs to the host's transport and cannot be set"
	case slices.Contains(earlier, name):
		return "is listed twice"
	}
	return ""
}

// nonConvertible is why an endpoint's protocol is never served through a
// conversion ("" when it may be): a WebSocket session and a host-managed
// task are not answers a converter reads or writes. (A token count is: it
// converts to another count, CONVERT-MATRIX §8.)
func nonConvertible(e manifest.Endpoint) string {
	switch {
	case e.WebSocket():
		return "a WebSocket protocol"
	case e.Task != nil:
		return "a task protocol"
	}
	return ""
}

// countTokensProtocol reports a token counting protocol: converted, but
// never suggested or selected by itself - it follows the generation protocol
// of its family.
func countTokensProtocol(protocol string) bool { return strings.HasSuffix(protocol, ".count_tokens") }

// protocolOwner finds the endpoints speaking protocol and who declares
// them: "" for this manifest, ownerCore for a built-in platform, else the
// plugin id of another installed plugin. ok is false when nobody the
// validator knows declares the protocol.
func (v *validator) protocolOwner(proto string) (endpoints []manifest.Endpoint, owner string, ok bool) {
	collect := func(list []manifest.Endpoint) []manifest.Endpoint {
		var out []manifest.Endpoint
		for _, e := range list {
			if e.Protocol == proto {
				out = append(out, e)
			}
		}
		return out
	}
	for _, p := range v.m.Platforms {
		if es := collect(p.Endpoints); len(es) > 0 {
			return es, "", true
		}
	}
	for _, p := range platforms.Builtin() {
		if es := collect(p.Endpoints); len(es) > 0 {
			return es, ownerCore, true
		}
	}
	for _, p := range v.opt.OtherPlatforms {
		if es := collect(p.Endpoints); len(es) > 0 {
			return es, p.PluginID, true
		}
	}
	return nil, "", false
}

// ownerCore names the core as the owner of a built-in protocol.
const ownerCore = "core"

// declaredProtocols are the protocols an account type declares: those of
// the endpoints it serves on the platforms the validator can resolve.
func (v *validator) declaredProtocols(at manifest.AccountType, ownPlatforms map[string]*manifest.Platform) []string {
	var out []string
	for _, ap := range at.Platforms {
		p := v.referencedPlatform(ap.Platform, ownPlatforms[ap.Platform])
		if p == nil {
			continue
		}
		for _, e := range p.Endpoints {
			if ap.SupportsEndpoint(e.ID) && !slices.Contains(out, e.Protocol) {
				out = append(out, e.Protocol)
			}
		}
	}
	return out
}

// suggestedProtocols validates accountTypes[].suggestedProtocols and
// conversionOptions: each suggestion is, once, an existing protocol a
// conversion may serve (nonConvertible) other than the type's own and not a
// token counting protocol (countTokensProtocol), and the
// options name a suggested protocol and known options. A protocol no
// installed converter connects to the type's own is a warning: the plugin
// providing the converter may be installed later. Offline packaging that
// cannot resolve a protocol of an external platform accepts it; the install
// check resolves it.
func (v *validator) suggestedProtocols(f string, at manifest.AccountType, ownPlatforms map[string]*manifest.Platform) {
	declared := v.declaredProtocols(at, ownPlatforms)
	for i, proto := range at.SuggestedProtocols {
		sf := fmt.Sprintf("%s.suggestedProtocols[%d]", f, i)
		endpoints, _, known := v.protocolOwner(proto)
		switch {
		case slices.Contains(at.SuggestedProtocols[:i], proto):
			v.add(sf, "suggested_protocol", "protocol %q is listed twice", proto)
		case slices.Contains(declared, proto):
			v.add(sf, "suggested_protocol", "protocol %q is one the account type declares itself", proto)
		case !known && v.opt.Tooling && protocolRe.MatchString(proto) && strings.Contains(proto, "."):
		case !known:
			v.add(sf, "suggested_protocol", "protocol %q does not exist", proto)
		case !endpoints[0].WebSocket() && nonConvertible(endpoints[0]) != "":
			// A WebSocket protocol is suggested like any other: its turns
			// reach a type without a WebSocket upstream over HTTP.
			v.add(sf, "suggested_protocol", "protocol %q is %s, which no conversion serves", proto, nonConvertible(endpoints[0]))
		case countTokensProtocol(proto):
			v.add(sf, "suggested_protocol", "protocol %q is a token counting protocol: it follows the generation protocol of its family and is not suggested by itself", proto)
		case v.opt.Convertible != nil && !slices.ContainsFunc(declared, func(to string) bool { return v.opt.Convertible(proto, to) }):
			v.warn(sf, "suggested_unserved", "no installed converter connects protocol %q to a protocol of account type %q", proto, at.ID)
		}
	}
	v.suggestedModelProtocols(f, at, declared)
	for _, proto := range sortedKeys(at.ConversionOptions) {
		of := f + ".conversionOptions." + proto
		if !slices.Contains(at.SuggestedProtocols, proto) && !slices.ContainsFunc(at.SuggestedModelProtocols, func(r manifest.ModelProtocolRule) bool {
			return slices.Contains(r.Protocols, proto)
		}) {
			v.add(of, "conversion_options", "protocol %q is not in suggestedProtocols or suggestedModelProtocols", proto)
		}
		for _, name := range sortedKeys(at.ConversionOptions[proto]) {
			switch value := at.ConversionOptions[proto][name]; {
			case !slices.Contains(manifest.ConversionOptionNames, name):
				v.add(of+"."+name, "conversion_options", "unknown option %q", name)
			case name == manifest.ConversionOptionModel && !manifest.ValidModelID(value):
				v.add(of+"."+name, "conversion_options", "%q is not a complete model id", value)
			}
		}
	}
}

// suggestedModelProtocols validates accountTypes[].suggestedModelProtocols,
// the default model_protocols of a new account: at most
// MaxSuggestedModelProtocols rules, each of complete model ids no other rule
// lists and of protocols listed once, each an existing protocol the type
// declares or a conversion may serve, neither a token counting nor a task
// protocol. A converted protocol no installed converter connects to the
// type's own is a warning, as for suggestedProtocols.
func (v *validator) suggestedModelProtocols(f string, at manifest.AccountType, declared []string) {
	if len(at.SuggestedModelProtocols) > manifest.MaxSuggestedModelProtocols {
		v.add(f+".suggestedModelProtocols", "suggested_model_protocols", "at most %d rules", manifest.MaxSuggestedModelProtocols)
	}
	owner := map[string]int{}
	for i, r := range at.SuggestedModelProtocols {
		rf := fmt.Sprintf("%s.suggestedModelProtocols[%d]", f, i)
		if len(r.Models) == 0 {
			v.add(rf+".models", "suggested_model_protocols", "a rule lists at least one model")
		}
		if len(r.Models) > manifest.MaxAccountModels {
			v.add(rf+".models", "suggested_model_protocols", "at most %d models per rule", manifest.MaxAccountModels)
		}
		for j, m := range r.Models {
			mf := fmt.Sprintf("%s.models[%d]", rf, j)
			if prev, dup := owner[m]; dup {
				v.add(mf, "suggested_model_protocols", "model %q is already in rule %d", m, prev)
				continue
			}
			owner[m] = i
			if !manifest.ValidModelID(m) {
				v.add(mf, "suggested_model_protocols", "%q is not a complete model id (no wildcards, no *)", m)
			}
		}
		if len(r.Protocols) == 0 {
			v.add(rf+".protocols", "suggested_model_protocols", "a rule lists at least one protocol")
		}
		for j, proto := range r.Protocols {
			pf := fmt.Sprintf("%s.protocols[%d]", rf, j)
			endpoints, _, known := v.protocolOwner(proto)
			switch {
			case slices.Contains(r.Protocols[:j], proto):
				v.add(pf, "suggested_model_protocols", "protocol %q is listed twice", proto)
			case !known && v.opt.Tooling && protocolRe.MatchString(proto) && strings.Contains(proto, "."):
			case !known:
				v.add(pf, "suggested_model_protocols", "protocol %q does not exist", proto)
			case countTokensProtocol(proto):
				v.add(pf, "suggested_model_protocols", "protocol %q is a token counting protocol: it follows the generation protocol of its family", proto)
			case slices.ContainsFunc(endpoints, func(e manifest.Endpoint) bool { return e.Task != nil }):
				v.add(pf, "suggested_model_protocols", "protocol %q is a task protocol, which a model rule does not bind", proto)
			case slices.Contains(declared, proto):
			case v.opt.Convertible != nil && !slices.ContainsFunc(declared, func(to string) bool { return v.opt.Convertible(proto, to) }):
				v.warn(pf, "suggested_unserved", "no installed converter connects protocol %q to a protocol of account type %q", proto, at.ID)
			}
		}
	}
}

// converters validates the top-level converters (manifest.Converter): each
// names, once, an existing protocol a conversion may serve and at least one
// side, with a known grade and signature families that are platform ids. A
// converter of a protocol the plugin does not own is a warning
// (converter_duplicate): it is installed, and takes effect only by the
// administrator's choice. Offline packaging accepts a protocol of an
// external platform it cannot resolve.
func (v *validator) converters() {
	if len(v.m.Converters) == 0 {
		return
	}
	if !v.hasCap(manifest.CapPlatformConverter) {
		v.add("converters", "converter_capability", "converters require capability %q (ConverterService)", manifest.CapPlatformConverter)
	}
	seen := map[string]bool{}
	for i, c := range v.m.Converters {
		f := fmt.Sprintf("converters[%d]", i)
		endpoints, owner, known := v.protocolOwner(c.Protocol)
		switch {
		case seen[c.Protocol]:
			v.add(f+".protocol", "converter_protocol", "protocol %q has two converters", c.Protocol)
		case !known && v.opt.Tooling && protocolRe.MatchString(c.Protocol) && strings.Contains(c.Protocol, "."):
		case !known:
			v.add(f+".protocol", "converter_protocol", "protocol %q does not exist", c.Protocol)
		case nonConvertible(endpoints[0]) != "":
			v.add(f+".protocol", "converter_protocol", "protocol %q is %s, which no conversion serves", c.Protocol, nonConvertible(endpoints[0]))
		case owner != "":
			v.warn(f+".protocol", "converter_duplicate", "protocol %q belongs to %s: this converter takes effect only when the administrator chooses it", c.Protocol, owner)
		}
		seen[c.Protocol] = true
		if !c.Inbound && !c.Outbound {
			v.add(f, "converter_protocol", "a converter provides the inbound side, the outbound side or both")
		}
		if c.Grade != "" && c.Grade != manifest.ConverterGradeGood && c.Grade != manifest.ConverterGradeFair {
			v.add(f+".grade", "converter_grade", "grade %q must be %q or %q", c.Grade, manifest.ConverterGradeGood, manifest.ConverterGradeFair)
		}
		for j, family := range c.SignatureFamilies {
			if !keyRe.MatchString(family) || slices.Contains(c.SignatureFamilies[:j], family) {
				v.add(fmt.Sprintf("%s.signatureFamilies[%d]", f, j), "converter_signature_families", "%q must be a platform id, listed once", family)
			}
		}
	}
}
