package grpcruntime

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/tokenizer"
	pluginv1 "github.com/Sub2API-Devs/sup2api/sdk/gen/pluginv1"
)

func (h *hostServer) CountTokens(ctx context.Context, in *pluginv1.CountTokensRequest) (*pluginv1.CountTokensResponse, error) {
	n, encoding, err := tokenizer.Count(ctx, in.GetText(), in.GetEncoding())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return &pluginv1.CountTokensResponse{Tokens: n, Encoding: encoding}, nil
}
