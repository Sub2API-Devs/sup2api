package account

import (
	"cmp"
	"context"

	"github.com/gin-gonic/gin"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
)

// accountTest is the console test of account a of type bt, with its
// credentials plain, answered on c.
type accountTest struct {
	s     *Service
	c     *gin.Context
	a     *row
	bt    core.AccountTypeBinding
	plain []byte
}

// run tests the account on the requested model ("" for none): the model
// and the protocols it is offered on with their endpoints
// (testProtocolSet), refused when there is none.
func (at accountTest) run(requested string) {
	ctx := at.c.Request.Context()
	// Naming the model is what makes a test explicit (CONTRACTS §122).
	tp := at.s.testProtocols(at.a, requested != "")
	model, testable := tp.testModel(requested, at.a.testModels())
	if !testable {
		err := errNoTestableProtocol.WithMessage(t(ctx, "this model has no protocol to test on this account",
			"这个模型在这个账号上没有可测试的协议")).WithDetails(map[string]any{"model": model})
		at.s.recordTest(ctx, at.a.ID, TestResult{Model: model, Message: err.Message, ErrorCode: err.Code, ErrorSource: "gateway"})
		httpapi.Fail(at.c, err)
		return
	}
	clientModel := model
	if model != "" {
		// The account's model mapping applies to test calls too (CONTRACTS §18).
		ref := core.AccountRef{ModelMapping: at.a.mapping()}
		model = ref.MapModel(model)
	}
	at.send(tp, testModels{requested: requested, client: clientModel, upstream: model})
}

// testModels are the models of a test: the one requested ("" for none),
// the client model tested and the upstream model the account maps it to.
type testModels struct{ requested, client, upstream string }

// send sends the test of models, once more when the upstream refused the
// account's credentials and they were renewed (withCredentialRetry); only
// the last result is recorded and answered.
func (at accountTest) send(tp testProtocolSet, m testModels) {
	ctx := at.c.Request.Context()
	var res TestResult
	var err error
	at.s.withCredentialRetry(ctx, at.a, at.plain, func(a *row, plain []byte) []byte {
		res, err = at.s.sendTest(ctx, at.bt, a, plain, tp, m)
		return refusedCredentials(res.upstreamStatus, plain)
	})
	if err != nil {
		at.s.recordTest(ctx, at.a.ID, res)
		httpapi.Fail(at.c, err)
		return
	}
	at.finish(res, m)
}

// sendTest sends the test of models on account a, its credentials plain,
// through the egress of its row, on the first of the protocols tp offers for
// the client model when its answers are the plugin's (testanswer.go), else
// as the plugin builds it on them. The error is the plugin's failure to
// build it, which the result says too.
func (s *Service) sendTest(ctx context.Context, bt core.AccountTypeBinding, a *row, plain []byte, tp testProtocolSet, m testModels) (TestResult, error) {
	// The test goes out through the row's proxy; without it nothing is
	// built or sent.
	eg, err := s.rowEgress(ctx, a)
	if err != nil {
		return TestResult{Model: m.upstream, Message: core.AsError(err).Message, ErrorCode: core.AsError(err).Code, ErrorSource: "gateway"}, nil
	}
	acct := a.pluginAccount(plain, eg.Proxy)
	protocols := tp.of(m.client)
	if answer, ok := answerTestOf(bt, tp, protocols); ok {
		return s.runAnswerTest(ctx, bt, answer, acct, eg, m.upstream), nil
	}
	// A test request is not served by a client endpoint, so Account.platform
	// is empty; the declaring plugin builds a request for the account type.
	req, err := bt.Client.BuildTestRequest(ctx, &pluginv1.BuildTestRequestRequest{
		Account: acct, Model: m.upstream, Protocols: protocols, Endpoints: tp.endpointsOf(protocols)})
	if ce, ok := failedPrecondition(err); ok {
		err = ce.WithMessage(inLocale(ctx, ce.Message))
	}
	if err != nil {
		return TestResult{Model: m.upstream, Message: core.AsError(err).Message, ErrorCode: core.AsError(err).Code, ErrorSource: "plugin"}, err
	}
	return s.runTest(ctx, bt, acct, eg, m.upstream, req, tp), nil
}

// finish records and answers the result of a test of models that ran.
func (at accountTest) finish(res TestResult, m testModels) {
	ctx := at.c.Request.Context()
	res.RequestedModel = m.requested
	if res.OK {
		// Without a model of its own the plugin chose one: the account has
		// no model list then, nor a mapping a client name would go through.
		res.Warnings = at.s.priceWarnings(ctx, at.a.ID, cmp.Or(m.client, res.Model))
	}
	at.s.recordTest(ctx, at.a.ID, res)
	httpapi.OK(at.c, res)
}
