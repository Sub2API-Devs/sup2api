package grpcruntime

import (
	"context"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// The plugin's ConverterService (design #25 §C.3). Its calls take no slot
// and no timeout of the runtime, like Execute: a conversion is part of a
// client's request and lasts as long as it does.

// handshake is what the last GetInfo of the process reported beside its
// capabilities.
type handshake struct {
	sdkVersion string
	irVersion  string
}

// Converter is the plugin's ConverterService, nil when its manifest does
// not declare platform.converter.v1.
func (i *Instance) Converter() core.ConverterPlugin {
	if !i.has(manifest.CapPlatformConverter) {
		return nil
	}
	return converterAdapter{i}
}

// SDKVersion is the SDK version the process reported, "" before its first
// handshake.
func (i *Instance) SDKVersion() string { return i.shook().sdkVersion }

// IRVersion is the highest IR version the process reported it speaks, ""
// when it reported none.
func (i *Instance) IRVersion() string { return i.shook().irVersion }

func (i *Instance) shook() handshake {
	if h := i.handshake.Load(); h != nil {
		return *h
	}
	return handshake{}
}

func converterOf(p *proc) pluginv1.ConverterServiceClient { return p.converter }

type converterAdapter struct{ i *Instance }

func (a converterAdapter) ParseRequest(ctx context.Context, in *pluginv1.ParseRequestIn) (*pluginv1.ParseRequestOut, error) {
	return invoke(a.i, ctx, classNoSlot, 0, converterOf, pluginv1.ConverterServiceClient.ParseRequest, in)
}

func (a converterAdapter) BuildRequest(ctx context.Context, in *pluginv1.BuildRequestIn) (*pluginv1.BuildRequestOut, error) {
	return invoke(a.i, ctx, classNoSlot, 0, converterOf, pluginv1.ConverterServiceClient.BuildRequest, in)
}

func (a converterAdapter) ReadResponse(ctx context.Context) (core.ConverterReadStream, error) {
	return openStream(a.i, ctx, func(p *proc) (core.ConverterReadStream, error) { return p.converter.ReadResponse(ctx) })
}

func (a converterAdapter) WriteResponse(ctx context.Context) (core.ConverterWriteStream, error) {
	return openStream(a.i, ctx, func(p *proc) (core.ConverterWriteStream, error) { return p.converter.WriteResponse(ctx) })
}

// openStream opens a stream of the current process that lasts until ctx
// ends, and counts it in flight until then: a draining instance waits for
// the replies being converted.
func openStream[S any](i *Instance, ctx context.Context, open func(*proc) (S, error)) (S, error) {
	var none S
	if i.draining.Load() {
		return none, i.unavailable("draining")
	}
	i.inflight.Add(1)
	if i.draining.Load() {
		i.finish()
		return none, i.unavailable("draining")
	}
	p := i.proc.Load()
	if p == nil {
		i.finish()
		s, _ := i.State()
		return none, i.unavailable(s)
	}
	stream, err := open(p)
	if err != nil {
		i.finish()
		return none, i.mapErr(err)
	}
	context.AfterFunc(ctx, i.finish)
	return stream, nil
}
