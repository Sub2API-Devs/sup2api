package core

import (
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

// domainGen is a Generation knowing one plugin platform.
type domainGen struct {
	Generation
	pb PlatformBinding
}

func (g domainGen) PlatformForProtocol(protocol string) (PlatformBinding, bool) {
	for _, ep := range g.pb.Platform.Endpoints {
		if ep.Protocol == protocol {
			return g.pb, true
		}
	}
	return PlatformBinding{}, false
}

// A built-in protocol has its listed domain with or without a generation;
// a plugin's follows its endpoint's kind; an unknown one is "other".
func TestProtocolDomainIn(t *testing.T) {
	g := domainGen{pb: PlatformBinding{Platform: manifest.Platform{ID: "acme", Endpoints: []manifest.Endpoint{
		{Protocol: "acme.chat", Kind: manifest.EndpointKindProxy},
		{Protocol: "acme.video", Kind: manifest.EndpointKindWebSocket},
	}}}}
	for protocol, want := range map[string]string{
		"openai.embeddings": ProtocolDomainEmbeddings, "gemini.embed": ProtocolDomainEmbeddings,
		"openai.images_edit": ProtocolDomainImages, "openai.responses_ws": ProtocolDomainChat,
		"gemini.count_tokens": ProtocolDomainCountTokens, "acme.chat": ProtocolDomainChat,
		"acme.video": ProtocolDomainOther, "nobody.chat": ProtocolDomainOther,
	} {
		if got := ProtocolDomainIn(g, protocol); got != want {
			t.Errorf("ProtocolDomainIn(%s) = %q, want %q", protocol, got, want)
		}
	}
	if got := ProtocolDomainIn(nil, "openai.images"); got != ProtocolDomainImages {
		t.Errorf("without a generation: %q", got)
	}
	if got := ProtocolDomainIn(nil, "acme.chat"); got != ProtocolDomainOther {
		t.Errorf("a plugin protocol without a generation: %q", got)
	}
}
