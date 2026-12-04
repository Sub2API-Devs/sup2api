package irwire

import (
	"fmt"

	"github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
)

// ---------------------------------------------------------------- parts

func (e *reqEncoder) parts(list []canon.Part) []*irv1.Part {
	var out []*irv1.Part
	for _, p := range list {
		out = append(out, e.part(p))
	}
	return out
}

func (e *reqEncoder) part(p canon.Part) *irv1.Part {
	w := &irv1.Part{Src: p.Path, Cache: encodeCache(p.Cache), ClientToken: p.GTS1, SignedBy: encodeSigner(p.SignedBy)}
	var sig []byte
	if p.Signature != "" {
		sig = []byte(p.Signature)
	}
	switch p.Kind {
	case canon.PartText:
		w.Kind = &irv1.Part_Text{Text: &irv1.Text{Text: p.Text, Signature: sig}}
	case canon.PartRefusal:
		w.Kind = &irv1.Part_Refusal{Refusal: &irv1.Refusal{Text: p.Text}}
	case canon.PartImage:
		img := &irv1.Image{Url: p.URL, Role: imageRoles.wire(p.ImageRole)}
		if mime, data, ok := splitDataURL(p.URL); ok {
			img.Url, img.MediaType, img.Data = "", mime, data
		}
		if p.Detail != nil {
			img.Detail, _ = p.Detail.Value.(string)
		}
		w.Kind = &irv1.Part_Image{Image: img}
	case canon.PartFile:
		f := &irv1.File{Url: p.URL, FileId: p.FileID, Filename: p.Filename, DeclaredType: p.DeclaredType, Text: p.Text, DataUrl: p.Data}
		if mime, data, ok := splitDataURL(p.Data); ok {
			f.DataUrl, f.MediaType, f.Data = "", mime, data
		}
		w.Kind = &irv1.Part_File{File: f}
	case canon.PartToolCall:
		call := &irv1.ToolCall{Signature: sig}
		if c := p.Call; c != nil {
			call.CallId, call.Name, call.Kind, call.Args = c.ID, c.Name, toolKinds.wire(c.Kind), c.Args
		}
		w.Kind = &irv1.Part_ToolCall{ToolCall: call}
	case canon.PartToolResult:
		res := &irv1.ToolResult{}
		if r := p.Result; r != nil {
			res.CallId, res.IsError, res.Unanswering, res.Parts = r.ID, r.IsError, r.Unanswering, e.parts(r.Parts)
		}
		w.Kind = &irv1.Part_ToolResult{ToolResult: res}
	case canon.PartThinking:
		w.Kind = &irv1.Part_Thinking{Thinking: &irv1.Thinking{Text: p.Text, Signature: sig, Sealed: p.Sealed, SealedBy: p.SealedBy}}
	}
	return w
}

func decodeParts(list []*irv1.Part, at string) ([]canon.Part, error) {
	var out []canon.Part
	for i, w := range list {
		p, err := decodePart(w, fmt.Sprintf("%s[%d]", at, i))
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func decodePart(w *irv1.Part, at string) (canon.Part, error) {
	p := canon.Part{Path: w.GetSrc(), GTS1: w.GetClientToken(), SignedBy: decodeSigner(w.GetSignedBy())}
	var err error
	if p.Cache, err = decodeCache(w.GetCache(), p.Path, at); err != nil {
		return p, err
	}
	// A signature the client gave on a part that is not reasoning sits at
	// the part.
	signed := func(sig []byte) {
		if p.Signature = string(sig); p.Signature != "" {
			p.SigPath = p.Path
		}
	}
	switch k := w.GetKind().(type) {
	case *irv1.Part_Text:
		p.Kind, p.Text = canon.PartText, k.Text.GetText()
		signed(k.Text.GetSignature())
	case *irv1.Part_Refusal:
		p.Kind, p.Text = canon.PartRefusal, k.Refusal.GetText()
	case *irv1.Part_Image:
		p.Kind, p.URL = canon.PartImage, k.Image.GetUrl()
		var ok bool
		if p.ImageRole, ok = imageRoles.canon(k.Image.GetRole()); !ok {
			return p, fmt.Errorf("irwire: %s: an image of a role this version does not know", at)
		}
		if len(k.Image.GetData()) > 0 {
			p.URL = joinDataURL(k.Image.GetMediaType(), k.Image.GetData())
		}
		if d := k.Image.GetDetail(); d != "" {
			p.Detail = &canon.Param{Name: "detail", Path: below(p.Path, "detail"), Value: d}
		}
	case *irv1.Part_File:
		f := k.File
		p.Kind, p.URL, p.FileID, p.Filename, p.DeclaredType, p.Text, p.Data = canon.PartFile, f.GetUrl(), f.GetFileId(), f.GetFilename(), f.GetDeclaredType(), f.GetText(), f.GetDataUrl()
		if len(f.GetData()) > 0 {
			p.Data = joinDataURL(f.GetMediaType(), f.GetData())
		}
	case *irv1.Part_ToolCall:
		kind, ok := toolKinds.canon(k.ToolCall.GetKind())
		if !ok || kind == canon.ToolWebSearch {
			return p, fmt.Errorf("irwire: %s: a tool call is a function or a custom call", at)
		}
		p.Kind, p.Call = canon.PartToolCall, &canon.Call{ID: k.ToolCall.GetCallId(), Name: k.ToolCall.GetName(), Kind: kind, Args: k.ToolCall.GetArgs()}
		signed(k.ToolCall.GetSignature())
	case *irv1.Part_ToolResult:
		parts, err := decodeParts(k.ToolResult.GetParts(), at+".tool_result.parts")
		if err != nil {
			return p, err
		}
		p.Kind, p.Result = canon.PartToolResult, &canon.Result{ID: k.ToolResult.GetCallId(), Parts: parts, IsError: k.ToolResult.GetIsError(), Unanswering: k.ToolResult.GetUnanswering()}
		if p.Result.IsError {
			p.Result.ErrorPath = p.Path
		}
	case *irv1.Part_Thinking:
		t := k.Thinking
		p.Kind, p.Text, p.Signature, p.Sealed, p.SealedBy = canon.PartThinking, t.GetText(), string(t.GetSignature()), t.GetSealed(), t.GetSealedBy()
	default:
		return p, fmt.Errorf("irwire: %s has no kind this version knows", at)
	}
	return p, nil
}

// ---------------------------------------------------------------- cache marks

// encodeCache writes a cache mark: the client's member whole, and its type
// and ttl when it has the usual shape.
func encodeCache(p *canon.Param) *irv1.CacheMark {
	if p == nil {
		return nil
	}
	w := &irv1.CacheMark{SrcName: p.Name, RawJson: rawJSON(p.Value)}
	if o, ok := p.Value.(map[string]any); ok {
		if o["type"] == "ephemeral" {
			w.Type = irv1.CacheMark_TYPE_EPHEMERAL
		}
		w.Ttl, _ = o["ttl"].(string)
	}
	return w
}

// decodeCache reads a cache mark of the element at src. One without the
// client's own value (a plugin's parse) is an ephemeral mark of the family
// that names it cache_control.
func decodeCache(w *irv1.CacheMark, src, at string) (*canon.Param, error) {
	if w == nil {
		return nil, nil
	}
	name := orPath(w.GetSrcName(), "cache_control")
	v, err := decodeJSON(w.GetRawJson(), at+".cache.raw_json")
	if err != nil {
		return nil, err
	}
	if v == nil {
		o := map[string]any{"type": "ephemeral"}
		if w.GetTtl() != "" {
			o["ttl"] = w.GetTtl()
		}
		v = o
	}
	return &canon.Param{Name: name, Path: below(src, name), Value: v}, nil
}

// ---------------------------------------------------------------- tools

// Names of the tool details the wire types.
const (
	detailStrict      = "strict"
	detailFormat      = "format"
	detailContextSize = "search_context_size"
	detailAllowed     = "allowed_domains"
	detailBlocked     = "blocked_domains"
	detailMaxUses     = "max_uses"
)

var cacheNames = []string{"cache_control", "prompt_cache_breakpoint"}

func (e *reqEncoder) tool(t canon.Tool) *irv1.Tool {
	w := &irv1.Tool{Kind: toolKinds.wire(t.Kind), Name: t.Name, Description: t.Description, SchemaJson: rawJSON(t.Schema), Src: t.Path}
	search := &irv1.WebSearch{UserLocation: encodeLocation(t.Location)}
	for _, d := range t.Details {
		if !e.detail(w, search, d) {
			w.Ext = append(w.Ext, e.asExt(d))
		}
	}
	w.WebSearch = orNil(search)
	return w
}

// detail puts a tool detail in its wire field; false when the wire has none
// for it, not for its value, or the field is taken.
func (e *reqEncoder) detail(w *irv1.Tool, search *irv1.WebSearch, d canon.Param) bool {
	switch d.Name {
	case detailStrict:
		b, ok := d.Value.(bool)
		if !ok || w.Strict != nil {
			return false
		}
		w.Strict = &b
		return true
	case cacheNames[0], cacheNames[1]:
		if w.Cache != nil {
			return false
		}
		w.Cache = encodeCache(&d)
		return true
	case detailFormat:
		f, ok := encodeCustomFormat(d.Value)
		if !ok || w.CustomFormat != nil {
			return false
		}
		w.CustomFormat = f
		return true
	case detailContextSize:
		s, ok := asString(d.Value)
		if ok {
			search.ContextSize = s
		}
		return ok
	case detailAllowed:
		list, ok := asStrings(d.Value)
		if ok {
			search.AllowedDomains = list
		}
		return ok
	case detailBlocked:
		list, ok := asStrings(d.Value)
		if ok {
			search.BlockedDomains = list
		}
		return ok
	case detailMaxUses:
		n, ok := asInt(d.Value)
		if ok = ok && n == int64(int32(n)); ok {
			uses := int32(n)
			search.MaxUses = &uses
		}
		return ok
	}
	return false
}

// encodeCustomFormat reads {"type": "text"} or {"type": "grammar",
// "syntax": ..., "definition": ...}.
func encodeCustomFormat(v any) (*irv1.CustomFormat, bool) {
	o, ok := v.(map[string]any)
	if !ok {
		return nil, false
	}
	typ, _ := o["type"].(string)
	f := &irv1.CustomFormat{Type: customFormats.wire(typ)}
	f.Syntax, _ = o["syntax"].(string)
	f.Definition, _ = o["definition"].(string)
	// Whole only when nothing but these members is there.
	n := 1
	for _, k := range []string{"syntax", "definition"} {
		if _, has := o[k]; has {
			n++
		}
	}
	return f, f.Type != irv1.CustomFormat_TYPE_UNSPECIFIED && n == len(o)
}

func decodeCustomFormat(f *irv1.CustomFormat) map[string]any {
	typ, _ := customFormats.canon(f.GetType())
	o := map[string]any{"type": typ}
	if f.GetType() == irv1.CustomFormat_TYPE_GRAMMAR {
		o["syntax"], o["definition"] = f.GetSyntax(), f.GetDefinition()
	}
	return o
}

func encodeLocation(loc map[string]any) *irv1.UserLocation {
	if len(loc) == 0 {
		return nil
	}
	w := &irv1.UserLocation{}
	w.City, _ = loc["city"].(string)
	w.Country, _ = loc["country"].(string)
	w.Region, _ = loc["region"].(string)
	w.Timezone, _ = loc["timezone"].(string)
	return w
}

func decodeLocation(w *irv1.UserLocation) map[string]any {
	if w == nil {
		return nil
	}
	loc := map[string]any{}
	for k, v := range map[string]string{"city": w.GetCity(), "country": w.GetCountry(), "region": w.GetRegion(), "timezone": w.GetTimezone()} {
		if v != "" {
			loc[k] = v
		}
	}
	return loc
}

// decodeTool reads a tool definition. Its details come in a fixed order:
// strict, the cache mark, the custom format, the search options, then the
// members the wire does not type.
func decodeTool(w *irv1.Tool, at string) (canon.Tool, error) {
	kind, ok := toolKinds.canon(w.GetKind())
	if !ok {
		return canon.Tool{}, fmt.Errorf("irwire: %s has no kind this version knows", at)
	}
	t := canon.Tool{Path: w.GetSrc(), Kind: kind, Name: w.GetName(), Description: w.GetDescription(), Location: decodeLocation(w.GetWebSearch().GetUserLocation())}
	var err error
	if t.Schema, err = decodeJSON(w.GetSchemaJson(), at+".schema_json"); err != nil {
		return t, err
	}
	detail := func(name string, v any) {
		t.Details = append(t.Details, canon.Param{Name: name, Path: below(t.Path, name), Value: v})
	}
	if w.Strict != nil {
		detail(detailStrict, w.GetStrict())
	}
	cache, err := decodeCache(w.GetCache(), t.Path, at)
	if err != nil {
		return t, err
	}
	if cache != nil {
		t.Details = append(t.Details, *cache)
	}
	if w.GetCustomFormat() != nil {
		detail(detailFormat, decodeCustomFormat(w.GetCustomFormat()))
	}
	if s := w.GetWebSearch(); s != nil {
		if s.GetContextSize() != "" {
			detail(detailContextSize, s.GetContextSize())
		}
		if len(s.GetAllowedDomains()) > 0 {
			detail(detailAllowed, anyStrings(s.GetAllowedDomains()))
		}
		if len(s.GetBlockedDomains()) > 0 {
			detail(detailBlocked, anyStrings(s.GetBlockedDomains()))
		}
		if s.MaxUses != nil {
			detail(detailMaxUses, intValue(int64(s.GetMaxUses())))
		}
	}
	for i, x := range w.GetExt() {
		v, err := decodeJSON(x.GetRaw(), fmt.Sprintf("%s.ext[%d].raw", at, i))
		if err != nil {
			return t, err
		}
		t.Details = append(t.Details, canon.Param{Name: x.GetKey(), Path: orPath(x.GetSrc(), below(t.Path, x.GetKey())), Value: v})
	}
	return t, nil
}
