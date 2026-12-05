package gateway

import (
	"maps"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/usagerules"
)

// typeRoute is how the current request reaches accounts of one account type
// (ARCHITECTURE 6.6, CONTRACTS §13): natively (the type declares the
// endpoint, or its form partner), through a protocol converter to a
// protocol the type declares, or - for a count_tokens request - answered by
// the core itself (local).
type typeRoute struct {
	binding core.AccountTypeBinding
	// platform is the platform served upstream: the endpoint's platform
	// when native, else the platform owning the upstream protocol.
	platform string
	// upstream is the protocol sent upstream (the last hop); equals the
	// endpoint protocol when native, upstreamLocal on a local route.
	upstream string
	// endpoint is the id of the platform endpoint the request goes upstream
	// on (core.UpstreamEndpoint, RequestMeta.upstream_endpoint); empty on a
	// local route.
	endpoint string
	// chunked: the upstream endpoint has a form partner (CONTRACTS §156), so
	// its whole reply is one event of its stream (formfit.go).
	chunked bool
	// conv is nil when native or local. It is the registry's converter
	// until the request is prepared for the route, then the converter bound
	// to the request (convert_policy.go).
	conv convert.Converter
	// grade orders the routes within a priority (CONVERT-MATRIX §5.2): native,
	// the converter's grade, or local.
	grade convert.Grade
	// hops are the protocols a converted route passes through, client first.
	hops []string
	// inbound and outbound are who provided the two sides of the route's
	// conversion when it was planned, for the record (conversionTrace);
	// zero when native or local.
	inbound, outbound core.ConverterProvider
	// local answers a count_tokens request without an upstream (§8).
	local bool
	// countFallback is set on the converted route of a count_tokens
	// request whose generation protocol has an inbound side: when the
	// request does not convert, its losses are refused or the upstream
	// count fails, the route answers with the local estimate instead
	// (localFallback), so a type serves the count whatever happens to the
	// conversion.
	countFallback bool
	// cross is set when the account type does not declare the protocol the
	// request is judged by (the client endpoint's, or for a count_tokens
	// request the generation protocol of its family): the request reaches
	// its accounts through a conversion, which an account opens in its
	// extra protocols or per model (core.ProtocolRules).
	cross bool
	// form is set on the route of a form conversion (core.ServesEndpoint,
	// CONTRACTS §155): the upstream endpoint is the client endpoint's form
	// partner, of the same protocol in the other stream mode; the request
	// goes as it is and the reply is reshaped into the client's form
	// (formfit.go). It converts nothing and is no cross route.
	form bool

	// passHeaders are the client headers handed to the plugin, boundHeaders
	// those of them an attempt on another account leaves out (CONTRACTS
	// §141.4).
	passHeaders, boundHeaders []string
	usage                     manifest.UsageRules
	// pluginUsage and usageEvents are the upstream endpoint's usageSource /
	// usageStreamEvents (CONTRACTS §25.3).
	//
	// They come off the endpoint and NOT off `usage` above, which is the
	// result of the §13 override chain: its last link,
	// AccountPlatform.usage[protocol], belongs to the account type's plugin -
	// a third party that has no business redirecting a call that goes to the
	// platform's plugin, and that (because an override replaces the whole
	// block) used to be able to switch the source off just by not mentioning
	// it. On the endpoint there is one reading and one writer.
	pluginUsage bool
	usageEvents []string
	// usageRequestFields are the request body paths the observation of a
	// relay that waits carries
	// (endpoint.usageRequestFields); nil for every endpoint that declares
	// none, which is how those pay nothing for the feature.
	usageRequestFields []string
	// resp is the response shape the upstream endpoint promises
	// (endpoint.response); respDeclared is false when no endpoint of the
	// upstream platform speaks the protocol, in which case there is nothing
	// to compare the actual response against. Note this is the *upstream*
	// endpoint on a converting route, not the client endpoint: the shape
	// being checked is the one the upstream answers with.
	resp         manifest.EndpointResp
	respDeclared bool
	// errorFormat is the error format of the upstream endpoint
	// (endpoint.errorFormat): the shape of the upstream's error answers. A
	// converting route whose client endpoint has another renders them in
	// the client's (preserveHTTPError).
	errorFormat string
	// answer is who writes the answers of the upstream endpoint
	// (manifest.AccountPlatform.AnswerOf): the upstream as it is, or the
	// type's plugin (answer_stream.go), which may then set the response
	// headers named in answerHeaders.
	answer        string
	answerHeaders map[string]bool
	// modelPath is the body path of the model in the upstream protocol
	// (empty when the model travels in the path); a converter placing the
	// client's model elsewhere names its own (convert.ModelLocator).
	modelPath string
	// adaptModel is the model the account type declares for the conversion
	// of the client protocol (manifest.AccountType.ConversionOptions),
	// handed to the converter (convert.Options.AdaptModel).
	adaptModel string
	// echoModel is set when the converter says where the upstream response
	// names the model that ran (convert.ResponseModelLocator): that model is
	// the record's upstream_model, over the account's mapping.
	echoModel bool
	// streamOnly is set when the account type declares the upstream protocol
	// in AccountPlatform.streamOnly (CONTRACTS §83): a non-streaming request
	// is sent upstream with streamPath set to true and its SSE answer is
	// collected into the non-streaming response. streamPath is the upstream
	// endpoint's request.streamPath.
	streamOnly      bool
	streamPath      string
	modelReferences []manifest.RequestModelReference
	// attemptRules are the attempt usage rules of the client endpoint and
	// of the upstream endpoint, with their platforms'.
	attemptRules []*manifest.AttemptUsageRule

	// conversions are the request converted for this route by upstream
	// model, at pick time and only when an account of the type is
	// considered (convert_policy.go): accounts mapping the request to
	// different models keep theirs. prepared is the one prepareRoute last
	// made the route's, which conv and body are of; unbound is the
	// registry's converter conv was bound from.
	conversions map[string]*preparedConversion
	prepared    *preparedConversion
	unbound     convert.Converter
	// body is the converted request of prepared.
	body []byte
}

// upstreamLocal is the upstream protocol recorded for a local route.
const upstreamLocal = "local"

// planRoutes lists the account types able to serve the endpoint: those
// declaring it (native), then those reaching it through a converter to a
// protocol they declare, on the endpoint's platform or another. Whether an
// account of a converted type serves the request is the account's choice
// (core.ProtocolRules). A count_tokens request goes native, else to a
// count protocol the type declares through a converter (falling back to the
// local estimate, typeRoute.countFallback), else is estimated locally when
// the type serves the generation protocol of its family (CONVERT-MATRIX §8).
func (c *call) planRoutes() {
	c.routes = map[core.AccountTypeKey]*typeRoute{}
	c.routeKeys = nil
	if c.platform != "" {
		for _, b := range c.gen.AccountTypesForPlatform(c.platform) {
			c.addNativeRoute(b)
		}
	}
	// Native (also for a type AccountTypesForPlatform does not list), then
	// converted, then for a count_tokens request local (§8).
	for _, b := range c.gen.AccountTypes() {
		if c.hasRoute(b) || b.Client == nil {
			continue
		}
		c.addNativeRoute(b)
		if !c.hasRoute(b) {
			c.addConvertedRoute(b)
		}
		if !c.hasRoute(b) {
			c.addLocalCountRoute(b)
		}
	}
	c.keepKindRoutes()
}

// keepKindRoutes keeps the routes the endpoint's kind allows. A WebSocket
// session is relayed as is to the account types whose plugin builds
// upstream WebSocket requests; any other type serving a protocol a turn
// converts to serves the turns over HTTP (websocket_bridge.go). A task
// submission is served natively by the platform plugin's own types.
func (c *call) keepKindRoutes() {
	if c.ep.WebSocket() {
		c.keepRoutes(func(rt *typeRoute) bool {
			return rt.conv != nil || rt.grade == convert.GradeNative && c.servesNatively(rt.binding)
		})
	}
	if c.ep.TaskSubmit() {
		c.keepRoutes(func(rt *typeRoute) bool {
			return rt.binding.Plugin.Key == c.plugin.Key && rt.upstream == c.ep.Protocol && rt.grade == convert.GradeNative
		})
	}
}

// hasRoute reports whether b has a route.
func (c *call) hasRoute(b core.AccountTypeBinding) bool {
	_, ok := c.routes[b.Key()]
	return ok
}

// addNativeRoute adds the route of b to the client endpoint, or to its form
// partner (core.ServesEndpoint), when b serves the endpoint as it is
// (servesNatively).
func (c *call) addNativeRoute(b core.AccountTypeBinding) {
	if c.platform == "" || b.Client == nil || !c.servesNatively(b) {
		return
	}
	if t, ok := core.ServesEndpoint(b, &c.pf, c.ep); ok {
		c.addRoute(b, t, nil)
	}
}

// clientRequest is what decides the upstream endpoint of the request
// (core.UpstreamEndpoint).
func (c *call) clientRequest() core.ClientRequest {
	return core.ClientRequest{Platform: &c.pf, Endpoint: c.ep, Stream: c.stream}
}

// servesNatively reports whether account type b serves the endpoint as it
// is when it declares it: a WebSocket endpoint only when b's plugin builds
// upstream WebSocket requests. Without that b is as if it did not declare
// the endpoint, and serves its turns over HTTP through a conversion like
// any other type (account.servesNatively).
func (c *call) servesNatively(b core.AccountTypeBinding) bool {
	return !c.ep.WebSocket() || hasCapability(b.Plugin.Manifest, manifest.CapPlatformWebSocket)
}

// keepRoutes drops the routes keep refuses.
func (c *call) keepRoutes(keep func(*typeRoute) bool) {
	keys := c.routeKeys[:0]
	for _, key := range c.routeKeys {
		if !keep(c.routes[key]) {
			delete(c.routes, key)
			continue
		}
		keys = append(keys, key)
	}
	c.routeKeys = keys
}

// addConvertedRoute adds the route of b to the protocol it declares that the
// endpoint protocol converts to best (core.BestConvertTarget), among those
// with an endpoint able to take the request (core.ClientRequest.Fits: it
// answers the request's stream mode, or its form partner does), on the
// endpoint core.UpstreamEndpoint picks.
func (c *call) addConvertedRoute(b core.AccountTypeBinding) {
	reg, r := c.g.conv.Registry(), c.clientRequest()
	t, ok := core.BestConvertTarget(c.gen, b, reg, c.ep.Protocol, func(ap manifest.AccountPlatform, def *manifest.Platform, ep manifest.Endpoint) bool {
		_, fits := r.Fits(ap, def, ep)
		return fits
	})
	if !ok {
		return
	}
	if up, ok := core.UpstreamEndpoint(c.gen, b, r, t.Endpoint.Protocol); ok {
		conv, _ := reg.Resolve(c.ep.Protocol, up.Endpoint.Protocol)
		c.addRoute(b, up, conv)
	}
}

// addLocalCountRoute adds the local route of b for a count_tokens request
// when the type serves the generation protocol of the request's family and
// that protocol has an inbound side to parse the request with
// (estimateTokens).
func (c *call) addLocalCountRoute(b core.AccountTypeBinding) {
	family := core.CountTokensFamily(c.ep.Protocol)
	if family == "" || !core.ServesProtocol(c.gen, b, c.g.conv.Registry(), family) {
		return
	}
	if _, _, ok := c.g.conv.Registry().Inbound(family); !ok {
		return
	}
	k := b.Key()
	c.routes[k] = &typeRoute{binding: b, platform: c.platform, upstream: upstreamLocal, grade: convert.GradeLocal,
		hops: []string{c.ep.Protocol}, local: true, cross: !core.DeclaresProtocol(c.gen, b, family)}
	c.routeKeys = append(c.routeKeys, k)
}

// addRoute records the route of b to target endpoint t, native without a
// converter (a form conversion when t.Form) and else converted
// (typeRoute.cross, the same the account module judges a protocol binding
// by, CONTRACTS §110.1). (An endpoint whose usage or task the platform's
// plugin states reaches only that plugin's account types: the registry
// binds no other, design §4.3.)
func (c *call) addRoute(b core.AccountTypeBinding, t core.EndpointTarget, conv convert.Converter) {
	k := b.Key()
	if _, dup := c.routes[k]; dup {
		return
	}
	rt := c.newRoute(b, t, conv)
	switch {
	case conv != nil:
		c.convertVia(rt, conv)
	case t.Form:
		rt.form, rt.grade, rt.hops = true, convert.GradeGood, []string{c.ep.Protocol, rt.upstream}
		rt.inbound = core.ConverterProvider{Provider: core.ConverterCore}
		rt.outbound = rt.inbound
	}
	c.routes[k] = rt
	c.routeKeys = append(c.routeKeys, k)
}

// newRoute is the route of b to endpoint t through conv (nil: native): pass
// headers come from the account type's entry for t's platform, else the
// platform; usage rules from the account type (per protocol), else the
// endpoint, else the platform.
func (c *call) newRoute(b core.AccountTypeBinding, t core.EndpointTarget, conv convert.Converter) *typeRoute {
	ap, ep, pf, y := t.Platform, t.Endpoint, &t.Definition, t.Endpoint.Protocol
	rt := &typeRoute{binding: b, platform: ap.Platform, upstream: y, endpoint: ep.ID, conv: conv, grade: convert.GradeNative,
		cross:              c.crossesTo(b, conv),
		passHeaders:        ap.ClientHeaders(pf),
		boundHeaders:       ap.AccountBoundHeaders,
		usage:              usagerules.For(ap, &ep, pf, y),
		pluginUsage:        ep.PluginUsage(),
		usageEvents:        ep.UsageStreamEvents,
		usageRequestFields: ep.UsageRequestFields,
		resp:               ep.Response,
		respDeclared:       y != "",
		errorFormat:        ep.ErrorFormat,
		answer:             ap.AnswerOf(ep.ID),
		answerHeaders:      nameSet(ap.AnswerHeaders),
		modelPath:          ep.Request.ModelPath,
		streamPath:         ep.Request.StreamPath,
		modelReferences:    ep.Request.ModelReferences}
	_, rt.chunked = pf.FormPartner(ep)
	rt.streamOnly = ap.StreamsOnly(y) && ep.Kind == manifest.EndpointKindProxy && ep.Response.Stream == "sse" && ep.Request.StreamPath != ""
	rt.attemptRules = append(attemptRulesOf(c.pf, c.ep), attemptRulesOf(*pf, ep)...)
	return rt
}

// convertVia makes rt a route through converter conv.
func (c *call) convertVia(rt *typeRoute, conv convert.Converter) {
	rt.grade, rt.hops = conv.Grade(), convert.Hops(conv)
	rt.inbound, rt.outbound, _ = c.g.conv.Registry().ProvidersOf(conv)
	if ml, ok := conv.(convert.ModelLocator); ok {
		rt.modelPath = ml.ModelPath()
	}
	if rl, ok := conv.(convert.ResponseModelLocator); ok {
		rt.usage, rt.echoModel = withModelPaths(rt.usage, rl), true
	}
	rt.adaptModel = rt.binding.Type.ConversionOptions[c.ep.Protocol][manifest.ConversionOptionModel]
	if family := core.CountTokensFamily(c.ep.Protocol); family != "" {
		_, _, rt.countFallback = c.g.conv.Registry().Inbound(family)
	}
}

// crossesTo reports whether the route of b through conv (nil: native) is
// cross (typeRoute.cross): converted, and for a count_tokens request the
// type not declaring the generation protocol of its family - as the local
// route and the account module judge it (core.ProtocolRules) - so that a
// type declaring gemini.generate but no gemini.count_tokens serves a
// converted Gemini count to every account serving Gemini. A form conversion
// (conv nil) is not cross: it converts no protocol (CONTRACTS §155).
func (c *call) crossesTo(b core.AccountTypeBinding, conv convert.Converter) bool {
	if conv == nil {
		return false
	}
	if family := core.CountTokensFamily(c.ep.Protocol); family != "" {
		return !core.DeclaresProtocol(c.gen, b, family)
	}
	return true
}

// localFallback is the local route a converted count_tokens route falls
// back to (typeRoute.countFallback).
func (c *call) localFallback(rt *typeRoute) *typeRoute {
	return &typeRoute{binding: rt.binding, platform: c.platform, upstream: upstreamLocal, grade: convert.GradeLocal,
		hops: []string{c.ep.Protocol}, local: true, cross: rt.cross}
}

// withModelPaths is rules reading the model at the converter's paths; the
// rest of the rules, the maps of the platform included, stays as it is.
func withModelPaths(rules manifest.UsageRules, rl convert.ResponseModelLocator) manifest.UsageRules {
	jsonPath, ssePath := rl.ResponseModelPaths()
	if rules.JSON != nil {
		j := *rules.JSON
		j.Map = withModel(j.Map, jsonPath)
		rules.JSON = &j
	}
	sse := make([]manifest.SSEUsageMap, len(rules.SSE))
	for i, s := range rules.SSE {
		s.Map = withModel(s.Map, ssePath)
		sse[i] = s
	}
	rules.SSE = sse
	return rules
}

// withModel is a copy of a usage map (nil included) reading the model at
// path.
func withModel(m map[string]string, path string) map[string]string {
	out := make(map[string]string, len(m)+1)
	maps.Copy(out, m)
	out[manifest.UsageModel] = path
	return out
}

// route returns the route of an account, nil when its type cannot serve
// this request.
func (c *call) route(ref *core.AccountRef) *typeRoute {
	return c.routes[core.AccountTypeKey{PluginKey: ref.PluginKey, Type: ref.Type}]
}

func hasCapability(m *manifest.Manifest, id string) bool {
	if m == nil {
		return false
	}
	for _, c := range m.Capabilities {
		if c.ID == id {
			return true
		}
	}
	return false
}
