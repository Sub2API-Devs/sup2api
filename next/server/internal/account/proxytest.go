package account

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/perm"
)

// What a proxy test found out (TestProxyResponse.verdict).
const (
	proxyReachable     = "reachable"      // the upstream answered
	proxyEdgeBlocked   = "edge_blocked"   // the proxy works, the upstream's edge refuses its exit address
	proxyFailed        = "proxy_error"    // the proxy cannot be reached or refuses to connect
	proxyUpstreamError = "upstream_error" // the proxy works, the upstream gave no usable answer
	proxyInvalid       = "invalid_proxy"  // the address breaks a rule, nothing was sent
)

const (
	// proxyTestGateway is the via of a test this node ran.
	proxyTestGateway = "gateway"
	codeProxyConnect = "proxy_connect_failed"
)

// AccountProxyTestInput names the proxy to test: a saved one or a pasted
// address. AccountID is the saved account the form edits.
type AccountProxyTestInput struct {
	ProxyChoice
	AccountID int64 `json:"account_id,omitempty"`
}

// AccountProxyTestResult answers POST
// /account-types/:plugin_key/:type/proxy/test. A proxy that does not work is
// a result too.
type AccountProxyTestResult struct {
	OK       bool   `json:"ok"`
	Verdict  string `json:"verdict"`
	Protocol string `json:"protocol,omitempty"`
	// ProxyURL is the pasted address with the protocol that connected, only
	// when it was pasted without one. It holds the password the caller sent;
	// a saved proxy's is never answered.
	ProxyURL     string              `json:"proxy_url,omitempty"`
	ProxyDisplay string              `json:"proxy_display,omitempty"`
	Target       string              `json:"target,omitempty"`
	Via          string              `json:"via,omitempty"`
	IP           string              `json:"ip,omitempty"`
	Location     *core.ProxyLocation `json:"location,omitempty"`
	StatusCode   int                 `json:"status_code,omitempty"`
	LatencyMs    int64               `json:"latency_ms"`
	ErrorCode    string              `json:"error_code,omitempty"`
	Message      string              `json:"message,omitempty"`
}

// connected reports whether the proxy's protocol is settled: the connection
// through it reached the upstream's edge.
func (r AccountProxyTestResult) connected() bool { return r.OK || r.Verdict == proxyEdgeBlocked }

// testProxy is POST /account-types/:plugin_key/:type/proxy/test: the account
// form's proxy tested by the type's plugin when it declares proxyTest, else
// from this node. Nothing is stored (CONTRACTS §179.7).
func (s *Service) testProxy(c *gin.Context) {
	ctx := c.Request.Context()
	var in AccountProxyTestInput
	if !httpapi.BindJSON(c, &in) {
		return
	}
	bt, ok := s.accountType(c.Param("plugin_key"), c.Param("type"))
	if !ok || bt.Client == nil {
		httpapi.Fail(c, core.InvalidFields(core.FieldError{Field: "type", Code: "unknown",
			Message: t(ctx, "unknown account type (is its plugin enabled?)", "未知的账号类型（插件是否已启用？）")}))
		return
	}
	refs, err := s.proxiesToTest(ctx, bt, in)
	var res AccountProxyTestResult
	if err == nil {
		res, err = s.testProxies(ctx, bt, in.AccountID, refs)
	}
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	// More than one candidate: the address was pasted without a scheme.
	if i := slices.IndexFunc(refs, func(r core.ProxyRef) bool { return r.Protocol == res.Protocol }); len(refs) > 1 && i >= 0 && res.connected() {
		res.ProxyURL = refs[i].URL().String()
	}
	httpapi.OK(c, res)
}

// proxiesToTest is the proxy of in as the caller may use it: one, or one per
// protocol when it was pasted without a scheme.
func (s *Service) proxiesToTest(ctx context.Context, bt core.AccountTypeBinding, in AccountProxyTestInput) ([]core.ProxyRef, error) {
	action, err := s.proxyTestAction(ctx, bt, in.AccountID)
	if err != nil {
		return nil, err
	}
	raw, err := in.pasted(ctx)
	if err != nil {
		return nil, err
	}
	switch {
	case raw != "":
		manage, err := s.scopeOf(ctx, perm.ProxyManage)
		if err != nil {
			return nil, err
		}
		return s.d.ProxyProber.PastedProxies(ctx, raw, manage)
	case in.ProxyID != nil:
		if err := s.checkProxyRef(ctx, in.ProxyID, action); err != nil {
			return nil, err
		}
		ref, err := s.d.ProxyProber.SavedProxy(ctx, *in.ProxyID)
		return []core.ProxyRef{ref}, err
	}
	return nil, core.InvalidFields(core.FieldError{Field: "proxy_url", Code: "required",
		Message: t(ctx, "select or enter a proxy to test", "请先选择或输入要测试的代理")})
}

// proxyTestAction is the account action the proxy is checked under: that of a
// proxy ticket for a new account, else updating or testing the saved one,
// which must be an account of the type's plugin the caller reaches with it.
func (s *Service) proxyTestAction(ctx context.Context, bt core.AccountTypeBinding, accountID int64) (perm.Key, error) {
	if accountID == 0 {
		return s.ticketAction(ctx)
	}
	for _, action := range []perm.Key{perm.AccountUpdate, perm.AccountTest} {
		a, err := s.loadIn(ctx, accountID, action)
		if err == nil && a.PluginKey == bt.Plugin.Key {
			return action, nil
		}
		if err != nil && core.AsError(err).Code != core.ErrNotFound.Code {
			return "", err
		}
	}
	return "", notFound(ctx)
}

// testProxies tests the candidates refs of one proxy for type bt.
func (s *Service) testProxies(ctx context.Context, bt core.AccountTypeBinding, accountID int64, refs []core.ProxyRef) (AccountProxyTestResult, error) {
	if !bt.Type.ProxyTest {
		return s.testProxiesHere(ctx, refs), nil
	}
	tried := make([]AccountProxyTestResult, 0, len(refs))
	for _, ref := range refs {
		out, err := bt.Client.TestProxy(ctx, &pluginv1.TestProxyRequest{AccountType: bt.Type.ID, Proxy: core.PluginProxy(&ref), AccountId: accountID})
		if status.Code(err) == codes.Unimplemented {
			return s.testProxiesHere(ctx, refs), nil
		}
		if err != nil {
			return AccountProxyTestResult{}, proxyTestError(ctx, ref, err)
		}
		res := pluginProxyResult(ref, out)
		if res.connected() || res.Verdict == proxyInvalid {
			return res, nil
		}
		tried = append(tried, res)
	}
	return bestProxyResult(tried), nil
}

// testProxiesHere tests refs from this node: whether they reach the internet,
// and from which address.
func (s *Service) testProxiesHere(ctx context.Context, refs []core.ProxyRef) AccountProxyTestResult {
	tried := make([]AccountProxyTestResult, 0, len(refs))
	for i, p := range s.d.ProxyProber.ProbeProxies(ctx, refs) {
		res := AccountProxyTestResult{
			OK: p.OK, Verdict: proxyReachable, Protocol: refs[i].Protocol, ProxyDisplay: refs[i].Display(), Via: proxyTestGateway,
			IP: p.IP, Location: p.Location, StatusCode: p.Status, LatencyMs: p.LatencyMs, Message: refs[i].Scrub(p.Message),
		}
		if p.OK {
			return res
		}
		res.Verdict, res.ErrorCode = proxyFailed, codeProxyConnect
		tried = append(tried, res)
	}
	return bestProxyResult(tried)
}

// pluginProxyResult is a plugin's answer about ref, without the proxy's
// credentials. A verdict the core does not know is no success.
func pluginProxyResult(ref core.ProxyRef, out *pluginv1.TestProxyResponse) AccountProxyTestResult {
	verdict := out.GetVerdict()
	if !slices.Contains([]string{proxyReachable, proxyEdgeBlocked, proxyFailed, proxyUpstreamError, proxyInvalid}, verdict) {
		verdict = proxyUpstreamError
	}
	return AccountProxyTestResult{
		OK: out.GetOk() && verdict == proxyReachable, Verdict: verdict, Protocol: ref.Protocol,
		ProxyDisplay: cmp.Or(ref.Scrub(out.GetProxyDisplay()), ref.Display()), Target: ref.Scrub(out.GetTarget()), Via: ref.Scrub(out.GetVia()), IP: out.GetIp(),
		StatusCode: int(out.GetStatusCode()), LatencyMs: out.GetLatencyMs(), ErrorCode: ref.Scrub(out.GetErrorCode()), Message: ref.Scrub(out.GetMessage()),
	}
}

// bestProxyResult is the answer when no candidate connected: the first that
// got further than its proxy, else the first, saying how each one failed.
func bestProxyResult(tried []AccountProxyTestResult) AccountProxyTestResult {
	best := tried[max(0, slices.IndexFunc(tried, func(r AccountProxyTestResult) bool { return r.Verdict != proxyFailed }))]
	if len(tried) == 1 {
		return best
	}
	// Messages may be "English / 中文": the languages stay apart.
	var en, zh []string
	bilingual := false
	for _, r := range tried {
		e, z, both := strings.Cut(cmp.Or(r.Message, r.ErrorCode, r.Verdict), " / ")
		if !both {
			z = e
		}
		en, zh, bilingual = append(en, r.Protocol+": "+e), append(zh, r.Protocol+": "+z), bilingual || both
	}
	best.Message = strings.Join(en, "; ")
	if bilingual {
		best.Message += " / " + strings.Join(zh, "；")
	}
	return best
}

// proxyTestError is why the plugin could not test ref, in the caller's
// language and without the proxy's credentials.
func proxyTestError(ctx context.Context, ref core.ProxyRef, err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return core.ErrUnavailable.WithMessage(t(ctx, "the proxy test timed out", "代理测试超时")).WithCause(err)
	}
	ce := core.AsError(err)
	return ce.WithMessage(inLocale(ctx, ref.Scrub(ce.Message)))
}

// inLocale is a plugin's message in the caller's language: plugins write
// "English / 中文" when they have both.
func inLocale(ctx context.Context, msg string) string {
	if en, zh, both := strings.Cut(msg, " / "); both {
		return t(ctx, en, zh)
	}
	return msg
}

// failedPrecondition is the FAILED_PRECONDITION a plugin answered a call with:
// what has to be settled first, in the plugin's own words. status.Convert
// would give the text of the whole error chain instead.
func failedPrecondition(err error) (*core.Error, bool) {
	if status.Code(err) != codes.FailedPrecondition {
		return nil, false
	}
	var ce *core.Error
	if !errors.As(err, &ce) {
		ce = core.ErrConflict.WithMessage(status.Convert(err).Message()).WithCause(err)
	}
	return ce, true
}
