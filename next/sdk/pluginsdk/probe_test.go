package pluginsdk_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

// The account probe calls reach the host as the plugin made them; a probe
// the host would refuse is refused before anything is sent.
func TestAccountProbeCalls(t *testing.T) {
	fh := pluginsdktest.NewFakeHost()
	var probes []*pluginv1.ProbeAccountModelRequest
	var states []*pluginv1.SetInspectedAccountAutoStateRequest
	fh.ListInspectableAccountsFunc = func(context.Context, *pluginv1.ListInspectableAccountsRequest) (*pluginv1.ListInspectableAccountsResponse, error) {
		return &pluginv1.ListInspectableAccountsResponse{
			Groups:   []*pluginv1.InspectableGroup{{Id: 1, Name: "default"}},
			Accounts: []*pluginv1.InspectableAccount{{Id: 7, PluginKey: "codex", NativeProtocols: []string{"openai.responses"}, GroupIds: []int64{1}}},
		}, nil
	}
	fh.ProbeAccountModelFunc = func(_ context.Context, in *pluginv1.ProbeAccountModelRequest) (*pluginv1.ProbeAccountModelResponse, error) {
		probes = append(probes, in)
		return &pluginv1.ProbeAccountModelResponse{Ok: true, Protocol: "openai.responses", Text: "1 2 3"}, nil
	}
	fh.SetInspectedAccountAutoStateFunc = func(_ context.Context, in *pluginv1.SetInspectedAccountAutoStateRequest) (*pluginv1.SetAccountAutomaticStateResponse, error) {
		states = append(states, in)
		return &pluginv1.SetAccountAutomaticStateResponse{Changed: true, Status: "auto_disabled"}, nil
	}
	p := &locker{}
	pluginsdktest.Start(t, p, pluginsdktest.Options{Host: fh, Manifest: []byte(lockManifest)})
	ctx := context.Background()

	list, err := pluginsdk.ListInspectableAccounts(ctx, p.host)
	require.NoError(t, err)
	require.Len(t, list.GetAccounts(), 1)
	require.Equal(t, []string{"openai.responses"}, list.GetAccounts()[0].GetNativeProtocols())
	require.Equal(t, "default", list.GetGroups()[0].GetName())

	out, err := pluginsdk.ProbeAccountModel(ctx, p.host, &pluginv1.ProbeAccountModelRequest{AccountId: 7, Model: "gpt-5", Prompt: "count"})
	require.NoError(t, err)
	require.True(t, out.GetOk())
	require.Equal(t, "1 2 3", out.GetText())
	require.Len(t, probes, 1)
	require.Equal(t, "gpt-5", probes[0].GetModel())

	for _, bad := range []*pluginv1.ProbeAccountModelRequest{
		{Model: "gpt-5", Prompt: "count"},
		{AccountId: 7, Prompt: "count"},
		{AccountId: 7, Model: "gpt-5"},
		{AccountId: 7, Model: "gpt-5", Prompt: strings.Repeat("x", protocol.ProbeMaxPrompt+1)},
		{AccountId: 7, Model: "gpt-5", Prompt: "count", MaxOutputTokens: -1},
	} {
		_, err := pluginsdk.ProbeAccountModel(ctx, p.host, bad)
		require.Equal(t, codes.InvalidArgument, status.Code(err), "%v", bad)
	}
	require.Len(t, probes, 1, "a refused probe reached the host")

	st, err := pluginsdk.SetInspectedAccountAutoState(ctx, p.host, &pluginv1.SetInspectedAccountAutoStateRequest{
		AccountId: 7, Action: pluginv1.AccountAutomaticState_ACTION_DISABLE, Reason: "answered as another model"})
	require.NoError(t, err)
	require.Equal(t, "auto_disabled", st.GetStatus())
	require.Len(t, states, 1)
	require.Equal(t, "answered as another model", states[0].GetReason())
}

// Before the plugin has a host, the calls fail at once.
func TestAccountProbeCallsRequireHost(t *testing.T) {
	ctx := context.Background()
	_, err := pluginsdk.ListInspectableAccounts(ctx, nil)
	require.ErrorIs(t, err, pluginsdk.ErrHostNotReady)
	_, err = pluginsdk.ProbeAccountModel(ctx, nil, &pluginv1.ProbeAccountModelRequest{})
	require.ErrorIs(t, err, pluginsdk.ErrHostNotReady)
	_, err = pluginsdk.SetInspectedAccountAutoState(ctx, nil, &pluginv1.SetInspectedAccountAutoStateRequest{})
	require.ErrorIs(t, err, pluginsdk.ErrHostNotReady)
}
