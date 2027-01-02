package grpcruntime

import (
	"context"
	"encoding/json"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/registry"
	pluginv1 "github.com/Sub2API-Devs/sup2api/sdk/gen/pluginv1"
)

// fakeProber is the account module's probe side, recording the calls and
// the plugin key each came with.
type fakeProber struct {
	*fakeAccounts
	probes []string
}

func (f *fakeProber) ListInspectableAccounts(_ context.Context, key string) (*pluginv1.ListInspectableAccountsResponse, error) {
	f.probes = append(f.probes, "list:"+key)
	return &pluginv1.ListInspectableAccountsResponse{Accounts: []*pluginv1.InspectableAccount{{Id: 9, PluginKey: "other"}}}, nil
}

func (f *fakeProber) ProbeAccountModel(_ context.Context, key string, in *pluginv1.ProbeAccountModelRequest) (*pluginv1.ProbeAccountModelResponse, error) {
	f.probes = append(f.probes, "probe:"+key)
	if in.GetModel() == "gpt-image-2" {
		return nil, core.NewError(400, "no_native_protocol", "no native protocol")
	}
	return &pluginv1.ProbeAccountModelResponse{Ok: true, Text: "1 2 3"}, nil
}

func (f *fakeProber) SetInspectedAccountAutoState(_ context.Context, key string, _ *pluginv1.SetInspectedAccountAutoStateRequest) (*pluginv1.SetAccountAutomaticStateResponse, error) {
	f.probes = append(f.probes, "state:"+key)
	return &pluginv1.SetAccountAutomaticStateResponse{Changed: true}, nil
}

func proberEnv(t *testing.T, grants registry.Grants) (*hostServer, *fakeProber) {
	t.Helper()
	h, acc := accountsEnv(t, grants)
	p := &fakeProber{fakeAccounts: acc}
	h.i.rt.o.Accounts = p
	return h, p
}

// Without the accounts.probe grant none of the three calls reaches the
// account module.
func TestHostAccountProbeNeedsGrant(t *testing.T) {
	ctx := t.Context()
	for _, grants := range []registry.Grants{{}, {"accounts.auto_state": json.RawMessage(`{"types":"own"}`)}} {
		h, p := proberEnv(t, grants)
		_, err1 := h.ListInspectableAccounts(ctx, &pluginv1.ListInspectableAccountsRequest{})
		_, err2 := h.ProbeAccountModel(ctx, &pluginv1.ProbeAccountModelRequest{AccountId: 9, Model: "gpt-5", Prompt: "count"})
		_, err3 := h.SetInspectedAccountAutoState(ctx, &pluginv1.SetInspectedAccountAutoStateRequest{AccountId: 9,
			Action: pluginv1.AccountAutomaticState_ACTION_DISABLE, Reason: "mismatch"})
		for i, err := range []error{err1, err2, err3} {
			if status.Code(err) != codes.PermissionDenied {
				t.Fatalf("grants %v, call %d: %v", grants, i, err)
			}
		}
		if len(p.probes) != 0 {
			t.Fatalf("a call without the grant reached the account module: %v", p.probes)
		}
	}
}

// With the grant the calls reach the account module with the plugin's key;
// a probe the host refuses does not, and a model without a native protocol
// is FAILED_PRECONDITION.
func TestHostAccountProbeWithGrant(t *testing.T) {
	ctx := t.Context()
	h, p := proberEnv(t, registry.Grants{"accounts.probe": json.RawMessage(`{}`)})
	if out, err := h.ListInspectableAccounts(ctx, &pluginv1.ListInspectableAccountsRequest{}); err != nil || len(out.GetAccounts()) != 1 {
		t.Fatalf("list: %v %v", out, err)
	}
	if out, err := h.ProbeAccountModel(ctx, &pluginv1.ProbeAccountModelRequest{AccountId: 9, Model: "gpt-5", Prompt: "count"}); err != nil || out.GetText() != "1 2 3" {
		t.Fatalf("probe: %v %v", out, err)
	}
	if _, err := h.ProbeAccountModel(ctx, &pluginv1.ProbeAccountModelRequest{AccountId: 9, Model: "gpt-image-2", Prompt: "count"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("no native protocol: %v", err)
	}
	if _, err := h.ProbeAccountModel(ctx, &pluginv1.ProbeAccountModelRequest{AccountId: 9, Model: "gpt-5"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("probe without a prompt: %v", err)
	}
	if _, err := h.SetInspectedAccountAutoState(ctx, &pluginv1.SetInspectedAccountAutoStateRequest{}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("state without an account: %v", err)
	}
	if out, err := h.SetInspectedAccountAutoState(ctx, &pluginv1.SetInspectedAccountAutoStateRequest{AccountId: 9,
		Action: pluginv1.AccountAutomaticState_ACTION_CLEAR}); err != nil || !out.GetChanged() {
		t.Fatalf("state: %v %v", out, err)
	}
	want := []string{"list:volc", "probe:volc", "probe:volc", "state:volc"}
	if len(p.probes) != len(want) {
		t.Fatalf("calls: %v", p.probes)
	}
	for i := range want {
		if p.probes[i] != want[i] {
			t.Fatalf("calls: %v", p.probes)
		}
	}
}

// A runtime whose account module serves no probes answers UNAVAILABLE.
func TestHostAccountProbeUnavailable(t *testing.T) {
	h, _ := accountsEnv(t, registry.Grants{"accounts.probe": json.RawMessage(`{}`)})
	if _, err := h.ListInspectableAccounts(t.Context(), &pluginv1.ListInspectableAccountsRequest{}); status.Code(err) != codes.Unavailable {
		t.Fatalf("no prober: %v", err)
	}
}
