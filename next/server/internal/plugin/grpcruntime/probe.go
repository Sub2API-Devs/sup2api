package grpcruntime

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// ------------------------------------------------------------------ account probes
//
// The account probe calls (CONTRACTS §163) reach the accounts of every
// plugin, so they need the "accounts.probe" grant, checked before anything
// else; the account module does the rest (core.AccountProber).

// prober is the account module's probe side, for a plugin holding the
// grant.
func (h *hostServer) prober(ctx context.Context) (core.AccountProber, error) {
	if err := h.require(ctx, protocol.ProbePermission); err != nil {
		return nil, err
	}
	p, ok := h.i.rt.o.Accounts.(core.AccountProber)
	if !ok {
		return nil, status.Error(codes.Unavailable, "account probes unavailable")
	}
	return p, nil
}

func (h *hostServer) ListInspectableAccounts(ctx context.Context, _ *pluginv1.ListInspectableAccountsRequest) (*pluginv1.ListInspectableAccountsResponse, error) {
	p, err := h.prober(ctx)
	if err != nil {
		return nil, err
	}
	out, err := p.ListInspectableAccounts(ctx)
	if err != nil {
		return nil, toStatus(err)
	}
	return out, nil
}

func (h *hostServer) ProbeAccountModel(ctx context.Context, in *pluginv1.ProbeAccountModelRequest) (*pluginv1.ProbeAccountModelResponse, error) {
	p, err := h.prober(ctx)
	if err != nil {
		return nil, err
	}
	if err := protocol.CheckProbe(in); err != nil {
		return nil, err
	}
	out, err := p.ProbeAccountModel(ctx, h.key(), in)
	if err != nil {
		return nil, toStatus(err)
	}
	return out, nil
}

func (h *hostServer) SetInspectedAccountAutoState(ctx context.Context, in *pluginv1.SetInspectedAccountAutoStateRequest) (*pluginv1.SetAccountAutomaticStateResponse, error) {
	p, err := h.prober(ctx)
	if err != nil {
		return nil, err
	}
	if in.GetAccountId() <= 0 {
		return nil, status.Error(codes.InvalidArgument, "account_id is required")
	}
	out, err := p.SetInspectedAccountAutoState(ctx, h.key(), in)
	if err != nil {
		return nil, toStatus(err)
	}
	return out, nil
}
