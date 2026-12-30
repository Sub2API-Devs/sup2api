package account

import (
	"errors"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/antigravity/internal/hubcfg"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

func TestCheckAccountProxyReady(t *testing.T) {
	const id = 1
	acc := &pluginv1.Account{Id: id}
	for _, tc := range []struct {
		name  string
		acc   *pluginv1.Account
		issue string
		kvErr error
		want  codes.Code
	}{
		{"no issue", acc, "", nil, codes.OK},
		{"another issue", acc, subhubclient.CodeVerificationRequired, nil, codes.OK},
		{"proxy refused", acc, subhubclient.CodeProxySyncRejected, nil, codes.FailedPrecondition},
		{"unreadable", acc, "", errors.New("kv down"), codes.Unavailable},
		{"unreadable, refused as last seen", acc, subhubclient.CodeProxySyncRejected, errors.New("kv down"), codes.FailedPrecondition},
		{"unsaved account", &pluginv1.Account{}, "", errors.New("kv down"), codes.OK},
		{"no account", nil, "", errors.New("kv down"), codes.OK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, h := newFixture(t)
			if tc.issue != "" {
				if err := s.IssueStore().SaveIssue(t.Context(), id, subhubclient.AccountIssue{Code: tc.issue}); err != nil {
					t.Fatal(err)
				}
			}
			h.kv.err = tc.kvErr
			mustNotChange(t, h, func() {
				if err := s.CheckAccountProxyReady(t.Context(), tc.acc); status.Code(err) != tc.want {
					t.Errorf("error = %v, want %v", err, tc.want)
				}
			})
		})
	}
}

func TestCheckAccountProxyReadyWithoutHost(t *testing.T) {
	s := NewService(ServiceConfig{Settings: hubcfg.DefaultSettings})
	if err := s.CheckAccountProxyReady(t.Context(), &pluginv1.Account{Id: 1}); err != nil {
		t.Fatal(err)
	}
}
