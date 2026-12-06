package manifest

import (
	"slices"
	"strings"
)

// Endpoint returns the endpoint of p with the given id.
func (p *Platform) Endpoint(id string) (Endpoint, bool) {
	for _, e := range p.Endpoints {
		if e.ID == id {
			return e, true
		}
	}
	return Endpoint{}, false
}

// FormPartner returns the endpoint of p that takes e's request in the other
// stream mode (Endpoint.FormOf, in either direction, CONTRACTS §156); ok is
// false when e has none.
func (p *Platform) FormPartner(e Endpoint) (Endpoint, bool) {
	for _, o := range p.Endpoints {
		if o.ID != e.ID && (o.ID == e.FormOf || (o.FormOf != "" && o.FormOf == e.ID)) {
			return o, true
		}
	}
	return Endpoint{}, false
}

// FormOfProblem says what is wrong with e.FormOf on p, "" when it is unset
// or valid: it names another endpoint of p that names no partner itself and
// that no other endpoint names, of the same protocol, method, kind and API
// version, and exactly one of the two streams (request.stream).
func (p *Platform) FormOfProblem(e Endpoint) string {
	if e.FormOf == "" {
		return ""
	}
	o, ok := p.Endpoint(e.FormOf)
	switch {
	case !ok || o.ID == e.ID:
		return "formOf must name another endpoint of the platform"
	case o.FormOf != "":
		return "formOf must name an endpoint without formOf"
	case slices.ContainsFunc(p.Endpoints, func(x Endpoint) bool { return x.ID != e.ID && x.FormOf == e.FormOf }):
		return "formOf must name an endpoint no other endpoint names"
	case o.Protocol != e.Protocol:
		return "formOf must name an endpoint of the same protocol"
	case o.Method != e.Method || o.Kind != e.Kind:
		return "formOf must name an endpoint of the same method and kind"
	case PathAPIVersion(o.Path) != PathAPIVersion(e.Path):
		return "formOf must name an endpoint of the same API version (first path segment)"
	case o.Request.Stream == e.Request.Stream:
		return "formOf must name the endpoint of the other stream mode (request.stream)"
	}
	return ""
}

// PathAPIVersion is the API version of an endpoint path: its first segment
// ("v1beta" of "/v1beta/models/:model:generateContent").
func PathAPIVersion(path string) string {
	seg, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	return seg
}
