package grpcruntime

import (
	"context"
	"net/http"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/registry"
)

// A FAILED_PRECONDITION is a conflict with the plugin's reason, and callers
// still tell it by its gRPC code.
func TestFailedPreconditionKeepsItsReason(t *testing.T) {
	const reason = "Hub refused proxy / Hub 拒绝了代理"
	refused := status.Error(codes.FailedPrecondition, reason)
	i := &Instance{pkg: &registry.Package{Key: "hub", Version: "1"}, caps: map[string]bool{manifest.CapPlatformAdapter: true}, sems: newSemaphores(Concurrency{Console: 1})}
	i.proc.Store(&proc{platform: &platformRPC{
		buildTest: func(context.Context, *pluginv1.BuildTestRequestRequest) (*pluginv1.BuildTestRequestResponse, error) {
			return nil, refused
		},
		buildModels: func(context.Context, *pluginv1.BuildModelsRequestRequest) (*pluginv1.BuildModelsRequestResponse, error) {
			return nil, refused
		},
	}})
	_, testErr := i.Platform().BuildTestRequest(t.Context(), &pluginv1.BuildTestRequestRequest{})
	_, modelsErr := i.Platform().BuildModelsRequest(t.Context(), &pluginv1.BuildModelsRequestRequest{})
	for name, err := range map[string]error{"test": testErr, "models": modelsErr} {
		ce := core.AsError(err)
		if ce.Status != http.StatusConflict || ce.Code != core.ErrConflict.Code || ce.Message != reason || status.Code(err) != codes.FailedPrecondition {
			t.Errorf("%s: %+v, gRPC code %v", name, ce, status.Code(err))
		}
	}
}
