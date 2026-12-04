package core

import (
	"context"
	"errors"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

// ConverterPlugin is a plugin's ConverterService (capability
// platform.converter.v1, design #25 §C.3): the conversion between the
// protocols its manifest declares converters of and the IR. The two request
// calls are unary; a reply is one stream that lives as long as the reply.
// The runtime bounds none of them: a conversion takes as long as its
// request, and a stream ends when its context does.
type ConverterPlugin interface {
	ParseRequest(ctx context.Context, in *pluginv1.ParseRequestIn) (*pluginv1.ParseRequestOut, error)
	BuildRequest(ctx context.Context, in *pluginv1.BuildRequestIn) (*pluginv1.BuildRequestOut, error)
	// ReadResponse and WriteResponse open the stream of one reply. The
	// caller cancels ctx when it is done with the stream, whether the
	// plugin ended it or not.
	ReadResponse(ctx context.Context) (ConverterReadStream, error)
	WriteResponse(ctx context.Context) (ConverterWriteStream, error)
}

// ErrPluginNotServing is in the chain of the error of a call a plugin's
// instance turned away because it is draining or not running (an upgrade, a
// restart): the plugin did not fail the call, it never had it.
var ErrPluginNotServing = errors.New("plugin not serving")

// ConverterReadStream is the stream of one reply being read into the IR.
type ConverterReadStream interface {
	Send(*pluginv1.ReadResponseIn) error
	Recv() (*pluginv1.ReadResponseOut, error)
	CloseSend() error
}

// ConverterWriteStream is the stream of one reply being written from the
// IR.
type ConverterWriteStream interface {
	Send(*pluginv1.WriteResponseIn) error
	Recv() (*pluginv1.WriteResponseOut, error)
	CloseSend() error
}

// ConverterBinding is the converters one running plugin provides.
type ConverterBinding struct {
	Plugin PluginInfo
	// Converters are those the plugin's manifest declares.
	Converters []manifest.Converter
	Client     ConverterPlugin
	// IRVersion is the highest IR version the plugin's SDK speaks
	// (GetInfoResponse.ir_version), "" when it reported none.
	IRVersion string
}

// ConverterGeneration is implemented by a Generation that knows the
// converters its plugins provide. Which of them is in effect is not the
// generation's to say: that follows from the protocols' owners and the
// administrators' choices (plugin/converters).
type ConverterGeneration interface {
	// ConverterProviders lists the plugins providing converters, by key.
	ConverterProviders() []ConverterBinding
}
