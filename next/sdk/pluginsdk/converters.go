package pluginsdk

import (
	"fmt"
	"time"

	"google.golang.org/grpc"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/irwire"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/internal/convserver"
)

// converterOptions are the converters a plugin serves (ConverterService,
// capability platform.converter.v1).
type converterOptions struct {
	protocols []string // in the order given, duplicates included
	sides     map[string]convserver.Side
	batching  *convserver.Batching
}

// WithConverter serves the converter of protocol next to what the plugin
// itself implements: in for clients speaking the protocol, out for
// accounts declaring it; either may be nil. The manifest declares the same
// sides (converters) and capability platform.converter.v1. A plugin that
// is nothing but converters uses sdk/pluginsdk/converter.Serve.
func WithConverter(protocol string, in irconv.Inbound, out irconv.Outbound) Option {
	return func(o *options) {
		c := &o.converters
		if c.sides == nil {
			c.sides = map[string]convserver.Side{}
		}
		c.protocols = append(c.protocols, protocol)
		c.sides[protocol] = convserver.Side{In: in, Out: out}
	}
}

// WithConverterBatching lets the events an outbound side reads share
// frames: a frame leaves at maxEvents events, at maxBytes bytes of them or
// maxDelay after its first event, 0 being no limit of that kind. Without
// the option every event is a frame of its own. Batching changes how the
// events travel, never the events: the host checks and counts events, not
// frames.
func WithConverterBatching(maxEvents, maxBytes int, maxDelay time.Duration) Option {
	return func(o *options) {
		o.converters.batching = &convserver.Batching{MaxEvents: maxEvents, MaxBytes: maxBytes, MaxDelay: maxDelay}
	}
}

// check reports what is wrong with the converters as given, and with the
// manifest's declaration of them when there is a manifest (declared is not
// nil): the host calls the sides the manifest declares, so they are the
// sides served.
func (c *converterOptions) check(m *manifest.Manifest, declared map[string]bool) error {
	if len(c.protocols) != len(c.sides) {
		return fmt.Errorf("a protocol has two converters (WithConverter): %v", c.protocols)
	}
	for protocol, side := range c.sides {
		if protocol == "" || side.In == nil && side.Out == nil {
			return fmt.Errorf("converter %q: a converter has a protocol and at least one side", protocol)
		}
	}
	if declared == nil {
		return nil
	}
	if len(c.sides) > 0 && !declared[manifest.CapPlatformConverter] {
		return fmt.Errorf("the plugin serves converters but the manifest does not declare capability %s", manifest.CapPlatformConverter)
	}
	if len(c.sides) != len(m.Converters) {
		return fmt.Errorf("the manifest declares %d converters, the plugin serves %d (WithConverter)", len(m.Converters), len(c.sides))
	}
	for _, d := range m.Converters {
		side, ok := c.sides[d.Protocol]
		if !ok || d.Inbound != (side.In != nil) || d.Outbound != (side.Out != nil) {
			return fmt.Errorf("converter %q: the manifest declares inbound=%t outbound=%t, the plugin serves inbound=%t outbound=%t",
				d.Protocol, d.Inbound, d.Outbound, side.In != nil, side.Out != nil)
		}
	}
	return nil
}

// irVersion is the IR version reported in GetInfo: this SDK's for a plugin
// with converters, none otherwise.
func (c *converterOptions) irVersion() string {
	if len(c.sides) == 0 {
		return ""
	}
	return irwire.Version
}

// register serves ConverterService when the plugin has converters.
func (c *converterOptions) register(s grpc.ServiceRegistrar) {
	if len(c.sides) > 0 {
		pluginv1.RegisterConverterServiceServer(s, convserver.New(c.sides, c.batching))
	}
}
