package convert

import (
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// Side is the side of a protocol a Provider provides.
type Side string

const (
	SideInbound  Side = "inbound"
	SideOutbound Side = "outbound"
)

// ProviderCore is the owner and provider of what the core has built in.
const ProviderCore = core.ConverterCore

// Provider says who provides one side of a protocol.
type Provider struct {
	Protocol string
	Side     Side
	// Owner is who owns the protocol: ProviderCore or a plugin's key.
	Owner string
	// Plugin is who provides the side: ProviderCore or a plugin's key.
	Plugin  string
	Version string
	// Grade is the side's own: GradeGood or GradeFair (the registry keeps
	// it within the two).
	Grade Grade
}

// Unit is what a Registry is built from: the sides of one protocol, or a
// transition converter (Legacy).
type Unit struct {
	// Protocol names the protocol of Inbound and Outbound, either of
	// which may be nil.
	Protocol string
	Inbound  Inbound
	Outbound Outbound
	// API names what the protocol is a protocol of, when several are
	// (gemini.generate and gemini.stream_generate: one API in two stream
	// modes); protocols of one API do not convert through the IR, only by a
	// form conversion (form.go). Empty: the protocol.
	API string
	// Owner, Plugin, Version and Grade fill the Provider of both sides;
	// empty means the core's, and a zero grade GradeGood.
	Owner, Plugin, Version string
	Grade                  Grade
	// Task is what the protocol's requests ask for (the zero value: a
	// reply). Needs are the capabilities (canon.CapImageOutput, ...) its
	// inbound side needs of an outbound side, Offers those its outbound
	// side offers. An inbound side converts to an outbound side of the
	// same task that offers all it needs (Registry).
	Task          canon.Task
	Needs, Offers []string

	// Legacy is a converter of one pair that does not go through the IR
	// (the image pairs, CONTRACTS §121), kept until its pair does. It
	// serves its pair in place of the two sides.
	// A unit with Legacy has nothing else.
	Legacy Converter
}

// builtinUnits returns the units of the default registry: the built-in
// protocols of the SDK (canon.Builtins), and the transition converters of
// the pairs that do not go through the IR yet, the image pairs
// (CONTRACTS §121), and the Responses WebSocket turns served over HTTP
// (responsesWSUnits).
func builtinUnits() []Unit {
	out := []Unit{
		{Legacy: newImagesResponses(protocolImages)}, {Legacy: newImagesResponses(protocolImagesEdit)},
	}
	for _, p := range canon.Builtins() {
		out = append(out, Unit{Protocol: p.Name, API: p.API, Inbound: p.Inbound, Outbound: p.Outbound, Task: p.Task, Needs: p.Needs, Offers: p.Offers})
	}
	return append(out, responsesWSUnits()...)
}
