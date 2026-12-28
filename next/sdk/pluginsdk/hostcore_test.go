package pluginsdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

// GetUsers asks the host at most protocol.GetUsersMaxIDs ids at a time and
// answers each user once, in the order asked.
func TestGetUsersBatches(t *testing.T) {
	fh := pluginsdktest.NewFakeHost()
	fh.Users = map[int64]*pluginv1.UserInfo{}
	ids := []int64{}
	for id := int64(1); id <= protocol.GetUsersMaxIDs+2; id++ {
		fh.Users[id] = &pluginv1.UserInfo{Id: id}
		ids = append(ids, id)
	}
	ids = append(ids, 1, 999999)
	p := &locker{}
	pluginsdktest.Start(t, p, pluginsdktest.Options{Host: fh, Manifest: []byte(lockManifest)})

	users, err := pluginsdk.GetUsers(context.Background(), p.host, ids)
	require.NoError(t, err)
	require.Len(t, users, protocol.GetUsersMaxIDs+2)
	for i, u := range users {
		require.Equal(t, int64(i+1), u.GetId())
	}
}

const settingsReqManifest = `{
  "apiVersion": 1, "key": "hubplug", "version": "0.1.0", "publisher": "test", "runtime": "grpc",
  "ui": {
    "settings": { "mode": "native", "component": "Settings", "upstreamFields": ["hub_base_url"] }
  }
}`

type settingsPushPlugin struct {
	host pluginsdk.Host
}

func (p *settingsPushPlugin) Init(ctx context.Context, h pluginsdk.Host) error {
	p.host = h
	_, err := h.SendPluginRequest(ctx, &pluginv1.SendPluginRequestRequest{
		Method: "POST",
		Url:    "https://hub1.example.com:18900/api/v1/init",
		Body:   []byte(`{"boot":true}`),
	})
	return err
}

func (p *settingsPushPlugin) Configure(ctx context.Context, cfg pluginsdk.Config) error {
	var in struct {
		HubBaseURL string `json:"hub_base_url"`
		Reject     bool   `json:"reject"`
	}
	if err := json.Unmarshal(cfg.JSON, &in); err != nil {
		return err
	}
	if in.Reject {
		return errors.New("rejected")
	}
	if in.HubBaseURL == "" {
		return nil
	}
	_, err := p.host.SendPluginRequest(ctx, &pluginv1.SendPluginRequestRequest{
		Method: "PUT",
		Url:    in.HubBaseURL + "/api/v1/settings",
		Body:   cfg.JSON,
	})
	return err
}

func TestSendPluginRequestLifecycleAndHostCheck(t *testing.T) {
	fh := pluginsdktest.NewFakeHost()
	fh.SendPluginRequestFunc = func(_ context.Context, in *pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte("ok:" + in.GetMethod())}, nil
	}
	p := &settingsPushPlugin{}
	h := pluginsdktest.Start(t, p, pluginsdktest.Options{
		Host:     fh,
		Manifest: []byte(settingsReqManifest),
		Config:   map[string]any{"hub_base_url": "https://hub1.example.com:18900"},
	})
	require.Len(t, fh.PluginRequests, 2)
	require.Equal(t, "https://hub1.example.com:18900/api/v1/init", fh.PluginRequests[0].GetUrl())
	require.Equal(t, "https://hub1.example.com:18900/api/v1/settings", fh.PluginRequests[1].GetUrl())

	// Live reconfigure to a new hub_base_url allows SendPluginRequest inside Configure immediately.
	errs := h.Configure(map[string]any{"hub_base_url": "https://hub2.example.com:18900"}, nil)
	require.Empty(t, errs)
	require.Len(t, fh.PluginRequests, 3)
	require.Equal(t, "https://hub2.example.com:18900/api/v1/settings", fh.PluginRequests[2].GetUrl())

	// A rejected Configure rolls FakeHost's active settings back to hub2.
	errs = h.Configure(map[string]any{"hub_base_url": "https://hub3.example.com:18900", "reject": true}, nil)
	require.NotEmpty(t, errs)
	_, err := pluginsdk.SendPluginRequest(context.Background(), p.host, &pluginv1.SendPluginRequestRequest{
		Url: "https://hub3.example.com:18900/api/v1/ping",
	})
	require.Equal(t, codes.PermissionDenied, status.Code(err))

	resp, err := pluginsdk.SendPluginRequest(context.Background(), p.host, &pluginv1.SendPluginRequestRequest{
		Url:        "https://hub2.example.com:18900/api/v1/ping",
		Background: true,
	})
	require.NoError(t, err)
	require.Equal(t, int32(200), resp.GetStatus())
	require.Equal(t, "ok:", string(resp.GetBody()))
}
