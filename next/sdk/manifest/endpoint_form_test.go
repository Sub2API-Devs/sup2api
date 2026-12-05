package manifest

import (
	"strings"
	"testing"
)

func TestFormOfProblem(t *testing.T) {
	gen := Endpoint{ID: "gen", Method: "POST", Path: "/v1/models/:m:generate", Protocol: "x.generate"}
	stream := Endpoint{ID: "stream", Method: "POST", Path: "/v1/models/:m:stream", Protocol: "x.generate", FormOf: "gen", Request: EndpointRequest{Stream: true}}
	cases := map[string]func(p *Platform){
		"":                  func(*Platform) {},
		"another endpoint":  func(p *Platform) { p.Endpoints[1].FormOf = "missing" },
		"without formOf":    func(p *Platform) { p.Endpoints[0].FormOf = "stream" },
		"same protocol":     func(p *Platform) { p.Endpoints[0].Protocol = "x.other" },
		"method and kind":   func(p *Platform) { p.Endpoints[0].Method = "GET" },
		"no other endpoint": func(p *Platform) { p.Endpoints = append(p.Endpoints, Endpoint{ID: "stream2", FormOf: "gen"}) },
		"API version":       func(p *Platform) { p.Endpoints[0].Path = "/v2/models/:m:generate" },
		"stream mode":       func(p *Platform) { p.Endpoints[0].Request.Stream = true },
	}
	for want, edit := range cases {
		p := Platform{Endpoints: []Endpoint{gen, stream}}
		edit(&p)
		got := p.FormOfProblem(p.Endpoints[1])
		if (want == "") != (got == "") || (want != "" && !strings.Contains(got, want)) {
			t.Errorf("%q: got %q", want, got)
		}
	}
	p := Platform{Endpoints: []Endpoint{gen, stream}}
	if o, ok := p.FormPartner(gen); !ok || o.ID != "stream" {
		t.Errorf("partner of gen: %q %v", o.ID, ok)
	}
	if o, ok := p.FormPartner(stream); !ok || o.ID != "gen" {
		t.Errorf("partner of stream: %q %v", o.ID, ok)
	}
}

func TestPathAPIVersion(t *testing.T) {
	if v := PathAPIVersion("/v1beta/models/:model:generateContent"); v != "v1beta" {
		t.Errorf("PathAPIVersion = %q", v)
	}
}
