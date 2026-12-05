package core

import (
	"context"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

// What the console shows of a protocol beside its id (design #25 §H): a
// name, and the domain of what it carries.

// Domains of a protocol (ProtocolDomain).
const (
	ProtocolDomainChat        = "chat"
	ProtocolDomainImages      = "images"
	ProtocolDomainEmbeddings  = "embeddings"
	ProtocolDomainCountTokens = "count_tokens"
	ProtocolDomainOther       = "other"
)

// builtinProtocols names the protocols of the built-in platforms and says
// what each carries. The names are those of the APIs, the same in every
// language.
var builtinProtocols = map[string]struct{ name, domain string }{
	"openai.chat":            {"OpenAI Chat Completions", ProtocolDomainChat},
	"openai.responses":       {"OpenAI Responses", ProtocolDomainChat},
	"openai.responses_ws":    {"OpenAI Responses (WebSocket)", ProtocolDomainChat},
	"openai.embeddings":      {"OpenAI Embeddings", ProtocolDomainEmbeddings},
	"openai.images":          {"OpenAI Images", ProtocolDomainImages},
	"openai.images_edit":     {"OpenAI Images Edit", ProtocolDomainImages},
	"anthropic.messages":     {"Anthropic Messages", ProtocolDomainChat},
	"anthropic.count_tokens": {"Anthropic Count Tokens", ProtocolDomainCountTokens},
	"gemini.generate":        {"Gemini generateContent", ProtocolDomainChat},
	"gemini.stream_generate": {"Gemini streamGenerateContent", ProtocolDomainChat},
	"gemini.count_tokens":    {"Gemini countTokens", ProtocolDomainCountTokens},
	"gemini.embed":           {"Gemini embedContent", ProtocolDomainEmbeddings},
	"gemini.batch_embed":     {"Gemini batchEmbedContents", ProtocolDomainEmbeddings},
}

// ProtocolLabel names a protocol: a built-in one with its API's name, a
// plugin's with the label of its platform in g and what follows the
// platform in its id ("Bedrock converse"), in every language of that
// label. Empty when g has no platform of the protocol.
func ProtocolLabel(g Generation, protocol string) LocalizedText {
	if p, ok := builtinProtocols[protocol]; ok {
		return LocalizedText{"en": p.name, "zh": p.name}
	}
	out := LocalizedText{}
	if g == nil {
		return out
	}
	pb, ok := g.PlatformForProtocol(protocol)
	if !ok {
		return out
	}
	name := strings.TrimPrefix(protocol, pb.Platform.ID+".")
	for lang, label := range pb.Platform.Label {
		out[lang] = label + " " + name
	}
	return out
}

// ProtocolDomain says what a protocol carries: a built-in one as listed, a
// plugin's by the kind of the endpoint ep speaking it (a proxy endpoint
// carries a conversation unless it says otherwise).
func ProtocolDomain(protocol string, ep manifest.Endpoint) string {
	if p, ok := builtinProtocols[protocol]; ok {
		return p.domain
	}
	if ep.Kind == "" || ep.Kind == manifest.EndpointKindProxy {
		return ProtocolDomainChat
	}
	return ProtocolDomainOther
}

// ProtocolDomainIn is the domain of a protocol as ProtocolDomain says it:
// a built-in one as listed, a plugin's by its endpoint in g; "other" when g
// has no platform of the protocol.
func ProtocolDomainIn(g Generation, protocol string) string {
	if p, ok := builtinProtocols[protocol]; ok {
		return p.domain
	}
	if g == nil {
		return ProtocolDomainOther
	}
	if pb, ok := g.PlatformForProtocol(protocol); ok {
		for _, ep := range pb.Platform.Endpoints {
			if ep.Protocol == protocol {
				return ProtocolDomain(protocol, ep)
			}
		}
	}
	return ProtocolDomainOther
}

// ProtocolAccounts counts the accounts opening a protocol their type does
// not declare (design #25 §H.3): Extra with extra_protocols, ModelRule
// with model_protocols entries only, Stale having it in extra_protocols
// while no conversion serves it with their type.
type ProtocolAccounts struct {
	Extra     int `json:"extra"`
	ModelRule int `json:"model_rule"`
	Stale     int `json:"stale"`
}

// ConverterImpact is what changing the inbound converter of a protocol
// touches (design #25 §H.4): the endpoints speaking the protocol and the
// accounts opening it through a conversion, by account type.
type ConverterImpact struct {
	Endpoints    []string              `json:"endpoints"`
	Accounts     int                   `json:"accounts"`
	AccountTypes []ConverterImpactType `json:"account_types"`
}

// ConverterImpactType is the accounts of one type in a ConverterImpact.
type ConverterImpactType struct {
	PluginKey string        `json:"plugin_key"`
	Type      string        `json:"type"`
	Label     LocalizedText `json:"label"`
	Accounts  int           `json:"accounts"`
}

// ProtocolUsage (owner: account) tells who uses the conversions of a
// protocol, whatever the caller may see of the accounts: only numbers
// leave it.
type ProtocolUsage interface {
	// ProtocolAccounts counts, per protocol, the accounts opening it
	// through a conversion; a protocol nobody opens has no entry.
	ProtocolAccounts(ctx context.Context) (map[string]ProtocolAccounts, error)
	// ConverterImpact is the impact of changing a protocol's inbound
	// converter; its lists are never nil.
	ConverterImpact(ctx context.Context, protocol string) (ConverterImpact, error)
}
