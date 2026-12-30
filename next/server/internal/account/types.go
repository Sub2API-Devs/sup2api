package account

import (
	"context"
	"encoding/json"
	"slices"
	"sort"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/platforms"
)

// AccountTypeView is one entry of GET /account-types (CONTRACTS §12, §13).
type AccountTypeView struct {
	Icon          string                 `json:"icon,omitempty"`
	PluginKey     string                 `json:"plugin_key"`
	PluginName    manifest.LocalizedText `json:"plugin_name"`
	PluginVersion string                 `json:"plugin_version"`
	// AssetBase prefixes form.page / form.component for iframe and native forms.
	AssetBase       string                 `json:"asset_base"`
	Trust           string                 `json:"trust"`
	Type            string                 `json:"type"`
	Label           manifest.LocalizedText `json:"label"`
	Description     manifest.LocalizedText `json:"description,omitempty"`
	CreationGroup   string                 `json:"creation_group,omitempty"`
	AuthMethodLabel manifest.LocalizedText `json:"auth_method_label,omitempty"`
	Form            FormView               `json:"form"`
	SensitiveFields []string               `json:"sensitive_fields"`
	// GuardedSettings are the settings fields restricted to official values
	// for callers without account:settings:custom (CONTRACTS §21.3); empty
	// when the type declares none.
	GuardedSettings []manifest.GuardedSetting `json:"guarded_settings"`
	// CustomUpstream reports that a caller without account:settings:custom
	// can still point an account of the type anywhere
	// (manifest.AccountType.CustomUpstream).
	CustomUpstream bool `json:"custom_upstream"`
	// DefaultModels / DefaultModelMapping are the plugin's suggestions the
	// console prefills into a new account (CONTRACTS §41); never null.
	DefaultModels       []string          `json:"default_models"`
	DefaultModelMapping map[string]string `json:"default_model_mapping"`
	// DefaultLimits are the plugin's suggested scheduling and limits of a new
	// account (CONTRACTS §68.5); absent when the type declares none.
	DefaultLimits    *DefaultLimitsView                       `json:"default_limits,omitempty"`
	CommonControls   map[string]manifest.AccountCommonControl `json:"common_controls,omitempty"`
	ExtensionsSchema json.RawMessage                          `json:"extensions_schema,omitempty"`
	// Platforms the account type declares, in declaration order.
	Platforms []TypePlatformView `json:"platforms"`
	// Endpoints lists the gateway endpoints this type can serve now.
	Endpoints []EndpointView `json:"endpoints"`
	// DeclaredProtocols are the protocols the type speaks itself, one entry
	// for each endpoint of its subsets; never null.
	DeclaredProtocols []DeclaredProtocol `json:"declared_protocols"`
	// SelectableProtocols are the protocols an account of the type may list
	// in extra_protocols now: those the type serves through a conversion.
	// SuggestedProtocols are the ones its plugin suggests opening, which the
	// console preselects for a new account (a create through the API opens
	// only what it lists). Neither is ever null.
	SelectableProtocols []SelectableProtocol `json:"selectable_protocols"`
	SuggestedProtocols  []string             `json:"suggested_protocols"`
	// SuggestedModelProtocols are the model_protocols its plugin suggests,
	// which the console prefills for a new account (a create through the
	// API sets only what it lists); never null.
	SuggestedModelProtocols []core.ModelProtocolRule `json:"suggested_model_protocols"`
	// ProxyTest is where the type's plugin tests a proxy against the
	// account's real upstream; absent when it has no such route, and the
	// core's own probe is what there is.
	ProxyTest *PluginProxyTestView `json:"proxy_test,omitempty"`
}

// DeclaredProtocol is a protocol an account type declares: an endpoint of
// its subset speaks it, and Answer says who is answerable for its answers
// (manifest.AnswerPassthrough or manifest.AnswerPlugin).
type DeclaredProtocol struct {
	Protocol   string `json:"protocol"`
	EndpointID string `json:"endpoint_id"`
	Answer     string `json:"answer"`
}

// declaredProtocols lists the protocols type b declares on the platforms
// of g, one entry for each endpoint of its subsets, in declaration order;
// never nil.
func declaredProtocols(g core.Generation, b core.AccountTypeBinding) []DeclaredProtocol {
	out := []DeclaredProtocol{}
	for _, ap := range b.Type.Platforms {
		pb, ok := g.Platform(ap.Platform)
		if !ok {
			continue
		}
		for _, ep := range pb.Platform.Endpoints {
			if ap.SupportsEndpoint(ep.ID) {
				out = append(out, DeclaredProtocol{Protocol: ep.Protocol, EndpointID: ep.ID, Answer: ap.AnswerOf(ep.ID)})
			}
		}
	}
	return out
}

// SelectableProtocol is a protocol an account of a type may open as an
// extra protocol (design #25 §H.2): the protocol of the type the
// conversion targets, its grade and who provides its two sides.
type SelectableProtocol struct {
	Protocol string                 `json:"protocol"`
	Label    manifest.LocalizedText `json:"label"`
	// Family is the platform of the protocol.
	Family string `json:"family"`
	// Domain is what the protocol carries (core.ProtocolDomain: chat,
	// images, embeddings, count_tokens, other); the form groups by it.
	Domain         string                 `json:"domain"`
	TargetProtocol string                 `json:"target_protocol"`
	Grade          string                 `json:"grade"`
	Inbound        core.ConverterProvider `json:"inbound"`
	Outbound       core.ConverterProvider `json:"outbound"`
	// LossyHints say what the conversion cannot carry, as its converter
	// states it, in the caller's language; never null.
	LossyHints []string `json:"lossy_hints"`
	// Suggested: the type's plugin suggests opening it.
	Suggested bool `json:"suggested"`
	// Legacy: a transition converter of the core serves the pair.
	Legacy bool `json:"legacy"`
}

// selectableProtocols lists the protocols of served an account of type at
// may open as extra protocols, in their order.
func selectableProtocols(ctx context.Context, g core.Generation, at manifest.AccountType, served []typeProtocol) []SelectableProtocol {
	out := []SelectableProtocol{}
	for _, tp := range served {
		if !tp.selectable() {
			continue
		}
		sp := SelectableProtocol{Protocol: tp.protocol, Label: manifest.LocalizedText(core.ProtocolLabel(g, tp.protocol)), Family: tp.platform,
			Domain:         core.ProtocolDomainIn(g, tp.protocol),
			TargetProtocol: tp.hops[len(tp.hops)-1], Grade: tp.grade, Inbound: tp.conv.Inbound, Outbound: tp.conv.Outbound,
			LossyHints: []string{}, Suggested: slices.Contains(at.SuggestedProtocols, tp.protocol), Legacy: tp.conv.Legacy}
		for _, h := range tp.conv.LossyHints {
			sp.LossyHints = append(sp.LossyHints, core.Text(ctx, h["en"], h["zh"]))
		}
		out = append(out, sp)
	}
	return out
}

// DefaultLimitsView is manifest.AccountDefaultLimits with the names of the
// account fields; absent fields keep the console's defaults.
type DefaultLimitsView struct {
	Priority       *int              `json:"priority,omitempty"`
	Weight         *int              `json:"weight,omitempty"`
	MaxConcurrency *int              `json:"max_concurrency,omitempty"`
	RPMLimit       *int              `json:"rpm_limit,omitempty"`
	TPMLimit       *int64            `json:"tpm_limit,omitempty"`
	SPMLimit       *int              `json:"spm_limit,omitempty"`
	ModelLimits    []core.ModelLimit `json:"model_limits,omitempty"`
}

func defaultLimitsView(d *manifest.AccountDefaultLimits) *DefaultLimitsView {
	if d == nil {
		return nil
	}
	v := &DefaultLimitsView{Priority: d.Priority, Weight: d.Weight, MaxConcurrency: d.MaxConcurrency, RPMLimit: d.RPMLimit, TPMLimit: d.TPMLimit, SPMLimit: d.SPMLimit}
	for _, l := range d.ModelLimits {
		v.ModelLimits = append(v.ModelLimits, withSPMWindow(core.ModelLimit{Models: l.Models, MaxConcurrency: l.MaxConcurrency, RPMLimit: l.RPMLimit, TPMLimit: l.TPMLimit, SPMLimit: l.SPMLimit}))
	}
	return v
}

// TypePlatformView is a platform declared by an account type. Available is
// false when the platform is not in the current generation (its plugin is
// disabled or not installed); Label is then null.
type TypePlatformView struct {
	ID        string                 `json:"id"`
	Label     manifest.LocalizedText `json:"label"`
	Builtin   bool                   `json:"builtin"`
	Available bool                   `json:"available"`
}

// FormView describes how the console renders the credentials form.
type FormView struct {
	Mode      string `json:"mode"`
	Page      string `json:"page,omitempty"`
	Component string `json:"component,omitempty"`
}

// EndpointView is a gateway endpoint an account type can serve. Native is
// false when the core converts the endpoint protocol to a protocol of one of
// the type's platforms, or estimates a count_tokens request itself. Grade is
// native, the conversion's grade (good, fair, discouraged) or local; Via
// lists the protocols a conversion passes through, client first
// (CONVERT-MATRIX §5.3).
type EndpointView struct {
	Method   string   `json:"method"`
	Path     string   `json:"path"`
	Protocol string   `json:"protocol"`
	Platform string   `json:"platform"`
	Native   bool     `json:"native"`
	Grade    string   `json:"grade"`
	Via      []string `json:"via,omitempty"`
	// Kind is "form" for a form conversion (core.ServesEndpoint, CONTRACTS
	// §155): the type declares the endpoint's form partner, which serves it
	// in the other stream mode, with nothing to open.
	Kind string `json:"kind,omitempty"`
	// conv is the conversion of a converted endpoint; cross is set when its
	// accounts open it themselves (core.CrossProtocol, as the gateway's
	// route judges it).
	conv  core.Conversion
	cross bool
}

func typeView(ctx context.Context, g core.Generation, b core.AccountTypeBinding, conv core.ProtocolConverters) AccountTypeView {
	v := AccountTypeView{
		PluginKey:               b.Plugin.Key,
		PluginVersion:           b.Plugin.Version,
		AssetBase:               b.Plugin.AssetBase,
		Trust:                   b.Plugin.Trust,
		Icon:                    b.Type.Icon,
		Type:                    b.Type.ID,
		Label:                   b.Type.Label,
		Description:             b.Type.Description,
		CreationGroup:           b.Type.CreationGroup,
		AuthMethodLabel:         b.Type.AuthMethodLabel,
		Form:                    FormView{Mode: b.Type.Form.Mode, Page: b.Type.Form.Page, Component: b.Type.Form.Component},
		SensitiveFields:         b.Type.SensitiveFields,
		GuardedSettings:         b.Type.GuardedSettings,
		CustomUpstream:          b.Type.CustomUpstream(),
		DefaultModels:           b.Type.DefaultModels,
		DefaultModelMapping:     b.Type.DefaultModelMapping,
		DefaultLimits:           defaultLimitsView(b.Type.DefaultLimits),
		CommonControls:          controlsView(b.Type.CommonControls),
		ExtensionsSchema:        b.Type.ExtensionsSchema,
		Platforms:               typePlatforms(g, b),
		Endpoints:               servedEndpoints(g, b, conv),
		DeclaredProtocols:       declaredProtocols(g, b),
		SelectableProtocols:     selectableProtocols(ctx, g, b.Type, typeProtocols(g, b, conv)),
		SuggestedProtocols:      append([]string{}, b.Type.SuggestedProtocols...),
		SuggestedModelProtocols: suggestedModelProtocols(b.Type.SuggestedModelProtocols),
		ProxyTest:               proxyTestView(b.Plugin),
	}
	if b.Plugin.Manifest != nil {
		v.PluginName = b.Plugin.Manifest.Name
		if v.Icon == "" {
			v.Icon = b.Plugin.Manifest.Icon
		}
	}
	if v.PluginName == nil {
		v.PluginName = manifest.LocalizedText{"en": b.Plugin.Key}
	}
	if v.SensitiveFields == nil {
		v.SensitiveFields = []string{}
	}
	if v.GuardedSettings == nil {
		v.GuardedSettings = []manifest.GuardedSetting{}
	}
	if v.DefaultModels == nil {
		v.DefaultModels = []string{}
	}
	if v.DefaultModelMapping == nil {
		v.DefaultModelMapping = map[string]string{}
	}
	return v
}

// typePlatforms lists the platforms declared by the account type.
func typePlatforms(g core.Generation, b core.AccountTypeBinding) []TypePlatformView {
	out := []TypePlatformView{}
	seen := map[string]bool{}
	for _, ap := range b.Type.Platforms {
		if seen[ap.Platform] {
			continue
		}
		seen[ap.Platform] = true
		v := TypePlatformView{ID: ap.Platform, Builtin: platforms.IsBuiltin(ap.Platform)}
		if pb, ok := g.Platform(ap.Platform); ok {
			v.Available, v.Builtin, v.Label = true, pb.Builtin, pb.Platform.Label
		}
		out = append(out, v)
	}
	return out
}

// servedEndpoints lists the endpoints the gateway routes to the account
// type (endpointView): native first, then by platform, path and method.
func servedEndpoints(g core.Generation, b core.AccountTypeBinding, conv core.ProtocolConverters) []EndpointView {
	out := []EndpointView{}
	for _, e := range g.Endpoints() {
		if v, ok := endpointView(g, b, conv, e); ok {
			out = append(out, v)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Native != b.Native {
			return a.Native
		}
		if a.Platform != b.Platform {
			return a.Platform < b.Platform
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		return a.Method < b.Method
	})
	return out
}

// endpointView is how the gateway routes endpoint e to the account type:
// natively when the type declares it (core.ServesEndpoint), through a form
// conversion when it declares its form partner (kind form, CONTRACTS
// §155); else through the best conversion to an endpoint it declares
// (core.BestConvertTarget), which an account serves only when it opens the
// protocol; else for a count_tokens endpoint estimated locally when the
// type serves its family's generation protocol (CONVERT-MATRIX §8). false
// when the type does not serve e. The stream mode is not known here; the
// gateway picks the upstream endpoint of a converted request per request.
func endpointView(g core.Generation, b core.AccountTypeBinding, conv core.ProtocolConverters, e core.EndpointBinding) (EndpointView, bool) {
	v := EndpointView{Method: e.Endpoint.Method, Path: e.Endpoint.Path, Protocol: e.Endpoint.Protocol, Platform: e.Platform}
	pb, _ := g.Platform(e.Platform)
	t, native := core.ServesEndpoint(b, &pb.Platform, e.Endpoint)
	ct, converted := core.BestConvertTarget(g, b, conv, v.Protocol, func(manifest.AccountPlatform, *manifest.Platform, manifest.Endpoint) bool { return true })
	switch family := core.CountTokensFamily(v.Protocol); {
	case native && t.Form:
		fc := core.FormConversion(v.Protocol)
		v.Grade, v.Via, v.Kind = fc.Grade, fc.Hops, core.ConversionKindForm
	case native && core.ServesNatively(b, e.Endpoint):
		v.Native, v.Grade = true, "native"
	case converted:
		v.Grade, v.Via, v.conv, v.cross = ct.Grade, ct.Hops, ct.Conversion, core.CrossProtocol(g, b, e.Endpoint)
	case family != "" && core.ServesProtocol(g, b, conv, family):
		v.Grade, v.cross = "local", core.CrossProtocol(g, b, e.Endpoint)
	default:
		return v, false
	}
	return v, true
}

func (s *Service) listTypes(c *gin.Context) {
	out := []AccountTypeView{}
	if g := s.gen(); g != nil {
		for _, b := range g.AccountTypes() {
			out = append(out, typeView(c.Request.Context(), g, b, s.d.Converters))
		}
	}
	// The generation lists a plugin's types in manifest order; keep it
	// within each plugin.
	sort.SliceStable(out, func(i, j int) bool { return out[i].PluginKey < out[j].PluginKey })
	httpapi.OK(c, out)
}

// PlatformView is one entry of GET /platforms (CONTRACTS §13).
type PlatformView struct {
	ID      string                 `json:"id"`
	Label   manifest.LocalizedText `json:"label"`
	Builtin bool                   `json:"builtin"`
	// PluginKey is the declaring plugin; null for built-in platforms.
	PluginKey *string `json:"plugin_key"`
	// PluginName is the declaring plugin's name; null for built-in platforms.
	PluginName   manifest.LocalizedText `json:"plugin_name"`
	Endpoints    []PlatformEndpointView `json:"endpoints"`
	AccountTypes []PlatformTypeView     `json:"account_types"`
}

// PlatformEndpointView is a gateway endpoint declared by a platform.
type PlatformEndpointView struct {
	ID       string `json:"id"`
	Method   string `json:"method"`
	Path     string `json:"path"`
	Protocol string `json:"protocol"`
	Billing  string `json:"billing"`
}

// PlatformTypeView is a registered account type serving a platform natively.
type PlatformTypeView struct {
	PluginKey string                 `json:"plugin_key"`
	Type      string                 `json:"type"`
	Label     manifest.LocalizedText `json:"label"`
}

// platformViews lists the platforms of the generation: built-in ones first,
// then plugin platforms, each sorted by id.
func platformViews(g core.Generation) []PlatformView {
	out := []PlatformView{}
	if g == nil {
		return out
	}
	for _, pb := range g.Platforms() {
		v := PlatformView{ID: pb.Platform.ID, Label: pb.Platform.Label, Builtin: pb.Builtin,
			Endpoints: []PlatformEndpointView{}, AccountTypes: []PlatformTypeView{}}
		if v.Label == nil {
			v.Label = manifest.LocalizedText{"en": pb.Platform.ID}
		}
		if !pb.Builtin {
			key := pb.Plugin.Key
			v.PluginKey = &key
			if pb.Plugin.Manifest != nil {
				v.PluginName = pb.Plugin.Manifest.Name
			}
		}
		for _, e := range pb.Platform.Endpoints {
			v.Endpoints = append(v.Endpoints, PlatformEndpointView{ID: e.ID, Method: e.Method, Path: e.Path,
				Protocol: e.Protocol, Billing: e.Billing})
		}
		for _, b := range g.AccountTypesForPlatform(pb.Platform.ID) {
			v.AccountTypes = append(v.AccountTypes, PlatformTypeView{PluginKey: b.Plugin.Key, Type: b.Type.ID,
				Label: b.Type.Label})
		}
		// Manifest order within each plugin, as in GET /account-types.
		sort.SliceStable(v.AccountTypes, func(i, j int) bool { return v.AccountTypes[i].PluginKey < v.AccountTypes[j].PluginKey })
		out = append(out, v)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Builtin != b.Builtin {
			return a.Builtin
		}
		return a.ID < b.ID
	})
	return out
}

func (s *Service) listPlatforms(c *gin.Context) {
	httpapi.OK(c, platformViews(s.gen()))
}

// MyPlatformView is one entry of GET /me/platforms (CONTRACTS §14.1): a
// platform available now, without account types or plugin details, so any
// signed-in user can preview the endpoints a key will reach.
type MyPlatformView struct {
	ID        string                 `json:"id"`
	Label     manifest.LocalizedText `json:"label"`
	Builtin   bool                   `json:"builtin"`
	Endpoints []PlatformEndpointView `json:"endpoints"`
}

// myPlatformViews lists the platforms of the generation in the order of
// platformViews (built-in first, then by id).
func myPlatformViews(g core.Generation) []MyPlatformView {
	all := platformViews(g)
	out := make([]MyPlatformView, 0, len(all))
	for _, v := range all {
		out = append(out, MyPlatformView{ID: v.ID, Label: v.Label, Builtin: v.Builtin, Endpoints: v.Endpoints})
	}
	return out
}

func (s *Service) listMyPlatforms(c *gin.Context) {
	httpapi.OK(c, myPlatformViews(s.gen()))
}

// typeLabel returns the label of an account type, or nil when the type is not
// registered in the current generation.
func (s *Service) typeLabel(pluginKey, typ string) manifest.LocalizedText {
	if b, ok := s.accountType(pluginKey, typ); ok {
		return b.Type.Label
	}
	return nil
}

// suggestedModelProtocols is the type's SuggestedModelProtocols in the
// account API shape; never nil.
func suggestedModelProtocols(in []manifest.ModelProtocolRule) []core.ModelProtocolRule {
	out := make([]core.ModelProtocolRule, len(in))
	for i, r := range in {
		out[i] = core.ModelProtocolRule{Models: append([]string{}, r.Models...), Protocols: append([]string{}, r.Protocols...)}
	}
	return out
}
