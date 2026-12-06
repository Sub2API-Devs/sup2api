package core

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

// Conversion loss policies (CONVERT-MATRIX §2.4, CONTRACTS §88): what a
// converted request may lose before an account refuses it. An account's
// policy overrides its group's; unset everywhere means allow.
const (
	LossPolicyAllow  = "allow"  // serve, recording the losses
	LossPolicySafe   = "safe"   // refuse when a tool definition, choice or call would be lost
	LossPolicyStrict = "strict" // refuse any loss
)

// ValidLossPolicy reports a known policy name.
func ValidLossPolicy(p string) bool {
	return p == LossPolicyAllow || p == LossPolicySafe || p == LossPolicyStrict
}

// EffectiveLossPolicy is the policy an account applies within a group: its
// own, else the group's, else allow.
func EffectiveLossPolicy(account, group string) string {
	switch {
	case account != "":
		return account
	case group != "":
		return group
	}
	return LossPolicyAllow
}

// LossPolicyInput is a conversion_loss_policy request field: absent (Set
// false), null (inherit, Value "") or a policy.
type LossPolicyInput struct {
	Set   bool
	Value string
}

func (in *LossPolicyInput) UnmarshalJSON(b []byte) error {
	in.Set = true
	if string(b) == "null" {
		in.Value = ""
		return nil
	}
	return json.Unmarshal(b, &in.Value)
}

// Validate returns the field error of an unknown policy, nil otherwise.
func (in LossPolicyInput) Validate(ctx context.Context, field string) []FieldError {
	if !in.Set || in.Value == "" || ValidLossPolicy(in.Value) {
		return nil
	}
	return []FieldError{{Field: field, Code: "invalid",
		Message: Text(ctx, "conversion loss policy must be allow, safe, strict or null", "协议转换丢失策略必须为 allow、safe、strict 或 null")}}
}

// Stored is the value written to the column: nil for inherit.
func (in LossPolicyInput) Stored() *string {
	if in.Value == "" {
		return nil
	}
	return &in.Value
}

// Conversion describes how the core serves a client protocol with an
// upstream protocol (ARCHITECTURE 6.6, CONVERT-MATRIX §2.1).
type Conversion struct {
	// Rank orders conversions, lower is better (the converter's grade).
	Rank int
	// Grade names the rank: good, fair or discouraged.
	Grade string
	// Hops are the two protocols, the client's first: a conversion passes
	// through no other.
	Hops []string
	// Inbound and Outbound are who provides the two sides of the
	// conversion: the client protocol's inbound side and the upstream
	// protocol's outbound side.
	Inbound, Outbound ConverterProvider
	// Legacy: a transition converter of the core serves the pair in place
	// of the two sides (CONVERT-MATRIX §0).
	Legacy bool
	// LossyHints say what the conversion cannot carry, as its converter
	// states it; what a request loses is still judged request by request.
	LossyHints []LocalizedText
	// Requires are the conversion options (manifest.ConversionOptionNames)
	// the converter cannot work without: an account type that does not set
	// them for the client protocol is not served through it.
	Requires []string
}

// ConversionKindForm is the kind the usage record and the console's
// account-type endpoint view give a form conversion: an endpoint served by
// its form partner of the same protocol (EndpointTarget.Form, CONTRACTS
// §155, §156). It is chosen per endpoint, never per protocol pair.
const ConversionKindForm = "form"

// ConverterCore is the provider and owner of what the core has built in.
const ConverterCore = "core"

// ConverterProvider is who provides one side of a conversion: Provider is
// ConverterCore or a plugin's key, Version the plugin's version ("" for
// the core).
type ConverterProvider struct {
	Provider string `json:"provider"`
	Version  string `json:"version"`
	// ThirdParty: the provider is not the owner of the side's protocol.
	ThirdParty bool `json:"third_party"`
}

// configured reports whether the options an account type sets for a client
// protocol cover what the conversion requires.
func (c Conversion) configured(options map[string]string) bool {
	return !slices.ContainsFunc(c.Requires, func(name string) bool { return options[name] == "" })
}

// FormConversion is a form conversion of protocol (EndpointTarget.Form,
// CONTRACTS §156.5) as a conversion is described to the usage record and
// the console: grade good, hops [protocol, protocol], both sides the
// core's; its kind is ConversionKindForm. Rank is the gateway's good grade
// (convert.GradeGood).
func FormConversion(protocol string) Conversion {
	side := ConverterProvider{Provider: ConverterCore}
	return Conversion{Rank: 1, Grade: "good", Hops: []string{protocol, protocol}, Inbound: side, Outbound: side}
}

// ConvertTarget is an endpoint of an account type that a converted request
// goes to, with the conversion.
type ConvertTarget struct {
	EndpointTarget
	Conversion
}

// BestConvertTarget returns the endpoint of b's available platforms that
// clientProtocol converts to best, among the endpoints of the type's subset
// accept admits that may receive a converted request at all (a proxy
// endpoint; the converter's task decides what it takes): the lowest rank,
// then the first declared, platforms in the type's
// order and endpoints in the platform's (CONVERT-MATRIX §5.1). The
// platform of the target does not matter: the client endpoint's own or
// another, whether the type's accounts serve the protocol is each account's
// choice (ProtocolRules). A conversion whose required options the type does
// not set for clientProtocol (Conversion.Requires) is no target: the
// protocol is then neither selectable nor routed. A protocol never converts
// to itself: its endpoints serve each other only as form partners
// (ServesEndpoint). accept is handed the endpoint's platform definition too.
func BestConvertTarget(g Generation, b AccountTypeBinding, conv ProtocolConverters, clientProtocol string,
	accept func(manifest.AccountPlatform, *manifest.Platform, manifest.Endpoint) bool) (best ConvertTarget, ok bool) {
	if conv == nil {
		return best, false
	}
	for _, ap := range b.Type.Platforms {
		pb, found := g.Platform(ap.Platform)
		if !found {
			continue
		}
		for _, ep := range pb.Platform.Endpoints {
			if ep.Protocol == clientProtocol || !ap.SupportsEndpoint(ep.ID) || !convertible(ep) || !accept(ap, &pb.Platform, ep) {
				continue
			}
			c, found := conv.Conversion(clientProtocol, ep.Protocol)
			if found && c.configured(b.Type.ConversionOptions[clientProtocol]) && (!ok || c.Rank < best.Rank) {
				best, ok = ConvertTarget{EndpointTarget{Platform: ap, Definition: &pb.Platform, Endpoint: ep}, c}, true
			}
		}
	}
	return best, ok
}

// convertible reports an endpoint that may receive a converted request: a
// proxy endpoint. Which requests convert to its protocol is the registry's
// to say (a count_tokens protocol pairs only with another, by task).
func convertible(ep manifest.Endpoint) bool {
	return ep.Kind == "" || ep.Kind == manifest.EndpointKindProxy
}

// DeclaresProtocol reports whether an account type declares a protocol: an
// endpoint of its subset on an available platform speaks it. The other
// protocols reach its accounts through a conversion only. It is the unit an
// administrator binds (CONTRACTS §110); whether the type serves one
// endpoint of the protocol is ServesEndpoint's to say.
func DeclaresProtocol(g Generation, b AccountTypeBinding, protocol string) bool {
	for _, ap := range b.Type.Platforms {
		pb, found := g.Platform(ap.Platform)
		if !found {
			continue
		}
		for _, ep := range pb.Platform.Endpoints {
			if ep.Protocol == protocol && ap.SupportsEndpoint(ep.ID) {
				return true
			}
		}
	}
	return false
}

// ServesNatively reports whether account type b, declaring endpoint ep,
// serves it as it is: a WebSocket endpoint only when b's plugin builds
// upstream WebSocket requests (platform.websocket.v1) and, at this moment,
// can dial them (UpstreamWebSocketer, CONTRACTS §157.5). Without that b is
// as if it did not declare ep, and serves its turns over HTTP through a
// conversion like any other type (CONVERT-MATRIX §3.5).
func ServesNatively(b AccountTypeBinding, ep manifest.Endpoint) bool {
	if !BuildsNatively(b, ep) {
		return false
	}
	if !ep.WebSocket() {
		return true
	}
	ws, ok := b.Client.(UpstreamWebSocketer)
	return !ok || ws.UpstreamWebSocket()
}

// BuildsNatively is the static part of ServesNatively: what b's manifest
// says, whatever b can dial at this moment. A WebSocket endpoint only when
// b's plugin declares platform.websocket.v1.
func BuildsNatively(b AccountTypeBinding, ep manifest.Endpoint) bool {
	if !ep.WebSocket() {
		return true
	}
	return b.Plugin.Manifest != nil && slices.ContainsFunc(b.Plugin.Manifest.Capabilities,
		func(c manifest.Capability) bool { return c.ID == manifest.CapPlatformWebSocket })
}

// UpstreamWebSocketer is implemented by a PlatformPlugin whose outbound
// WebSocket handshakes may not always be possible: a plugin sending its
// connections through a transport bridge dials WebSocket upstreams only
// while the bridge serves the upgrade (CONTRACTS §157.5). A client without
// it always can.
type UpstreamWebSocketer interface {
	UpstreamWebSocket() bool
}

// CrossProtocol reports whether a converted request to client endpoint ep
// is cross for account type b: it reaches b's accounts only where each
// opens it (ProtocolRules.Serves, CONTRACTS §110.1), because b does not
// declare the protocol it is judged by - ep's, for a count_tokens endpoint
// the generation protocol of its family - or its manifest does not build ep
// as it is (BuildsNatively). An endpoint of a protocol b
// declares that b reaches only through a conversion is not cross: the
// account's binding of the protocol decides it, as for every endpoint of
// the protocol (CONTRACTS §156.1). So image edits converted to Responses
// for a type declaring image generations alone, and a WebSocket endpoint b
// builds but cannot dial at this moment (ServesNatively false: its switch
// off, its plugin or transport bridge restarting), served through the HTTP
// bridge to the accounts opening the protocol in their protocols (CONTRACTS
// §157.5). Both are static, so an account's binding stays valid and served
// whatever the runtime judges. The gateway's routes
// and the account module's protocol views and checks all judge by it.
func CrossProtocol(g Generation, b AccountTypeBinding, ep manifest.Endpoint) bool {
	judged := ep.Protocol
	if family := CountTokensFamily(judged); family != "" {
		judged = family
	}
	return !BuildsNatively(b, ep) || !DeclaresProtocol(g, b, judged)
}

// ServesProtocol reports whether an account type serves a protocol, natively
// (it declares it) or through a conversion.
func ServesProtocol(g Generation, b AccountTypeBinding, conv ProtocolConverters, protocol string) bool {
	if DeclaresProtocol(g, b, protocol) {
		return true
	}
	_, ok := BestConvertTarget(g, b, conv, protocol, func(manifest.AccountPlatform, *manifest.Platform, manifest.Endpoint) bool { return true })
	return ok
}

// CountTokensFamily is the generation protocol whose servers can estimate a
// count_tokens protocol locally (CONVERT-MATRIX §8), "" for any other
// protocol.
func CountTokensFamily(protocol string) string {
	switch protocol {
	case "anthropic.count_tokens":
		return "anthropic.messages"
	case "gemini.count_tokens":
		return "gemini.generate"
	}
	return ""
}

// ConversionTrace is usage_logs.conversion (CONVERT-MATRIX §7): how the
// request was converted for the account that served it, and which account
// types refused it. nil for a native request nothing was refused for.
type ConversionTrace struct {
	V     int    `json:"v"`
	Grade string `json:"grade"`
	// Kind is ConversionKindForm when the final route is a form conversion
	// (EndpointTarget.Form, CONTRACTS §156): the reply only changed form,
	// nothing was converted between protocols. Absent otherwise.
	Kind string `json:"kind,omitempty"`
	// Hops are the protocols passed through, client first; absent when the
	// final route is native.
	Hops []string `json:"hops,omitempty"`
	// Inbound and Outbound are who provided the two sides of the
	// conversion (Conversion.Inbound, Outbound) when the request was
	// routed: the one to look at when a converted reply is wrong. Absent
	// when the final route is native or local.
	Inbound  *ConverterProvider `json:"inbound,omitempty"`
	Outbound *ConverterProvider `json:"outbound,omitempty"`
	// Policy is the effective loss policy of the serving account.
	Policy string `json:"policy,omitempty"`
	// Lost and ResponseLost list the request and response paths left out,
	// by loss category.
	Lost         map[string][]string `json:"lost,omitempty"`
	ResponseLost map[string][]string `json:"response_lost,omitempty"`
	// Omitted counts the paths beyond the cap.
	Omitted  int                   `json:"omitted"`
	Rejected []ConversionRejection `json:"rejected,omitempty"`
}

// ConversionRejection is an account type that could not serve the request:
// its policy refused a loss (Policy, Category, Path) or the request cannot
// be converted to its protocol at all (Error).
type ConversionRejection struct {
	Type     string `json:"type"` // plugin_key/type
	Policy   string `json:"policy,omitempty"`
	Category string `json:"category,omitempty"`
	Path     string `json:"path,omitempty"`
	Error    string `json:"error,omitempty"`
}
