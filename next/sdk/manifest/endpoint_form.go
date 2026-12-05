package manifest

import "strings"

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
// or valid: it names another endpoint of p, of the same protocol and API
// version (first path segment), that names no partner itself, and exactly
// one of the two streams (request.stream).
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
	case o.Protocol != e.Protocol:
		return "formOf must name an endpoint of the same protocol"
	case firstSegment(o.Path) != firstSegment(e.Path):
		return "formOf must name an endpoint of the same API version (first path segment)"
	case o.Request.Stream == e.Request.Stream:
		return "formOf must name the endpoint of the other stream mode (request.stream)"
	}
	return ""
}

func firstSegment(path string) string {
	seg, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	return seg
}
