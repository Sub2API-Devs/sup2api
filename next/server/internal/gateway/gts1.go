package gateway

import (
	"context"
	"log/slog"
	"strconv"
	"strings"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert/gts1"
)

// Gemini thought signatures through Anthropic clients (CONVERT-MATRIX
// §9.10). An Anthropic Messages request converted for a Gemini account
// gets the account's gts1 binding: the reply carries the account's
// signatures under it, and the history replays the ones it issued. When
// Gemini rejects a replayed signature, the attempt runs once more on the
// same account without replaying any (recovering). A request for any other
// upstream has its gts1 values stripped first (bodyFor).

// gts1State is a request's gts1 bookkeeping.
type gts1State struct {
	// noReplay holds the accounts that rejected a replayed signature.
	noReplay map[int64]bool
	// stripped is the body without gts1 values, of body version version.
	stripped []byte
	version  uint64
}

// signatureOptions are the gts1 facts of one account's conversion.
type signatureOptions struct {
	binding  string
	noReplay bool
}

// gts1Client reports a client protocol whose history may carry gts1
// values.
func gts1Client(protocol string) bool {
	return protocol == "anthropic.messages" || protocol == "anthropic.count_tokens"
}

// geminiUpstream reports a route whose upstream is Gemini.
func geminiUpstream(rt *typeRoute) bool {
	return strings.HasPrefix(rt.upstream, manifest.PlatformGemini+".")
}

// signatureOptions are ref's gts1 facts for rt: a binding for an Anthropic
// Messages request converted for Gemini, none otherwise.
func (c *call) signatureOptions(rt *typeRoute, ref *core.AccountRef) signatureOptions {
	if c.ep.Protocol != "anthropic.messages" || !geminiUpstream(rt) {
		return signatureOptions{}
	}
	return signatureOptions{binding: gts1.Binding(c.g.gts1Secret, strconv.FormatInt(ref.ID, 10)),
		noReplay: c.conversion.gts1.noReplay[ref.ID]}
}

// conversionKey keys a route's conversions: the upstream model, and the
// binding when the request carries gts1 values (only then does the
// converted request depend on the account). The reply's binding is set per
// attempt (prepareRoute), so a request without gts1 values converts once
// for all accounts.
func (c *call) conversionKey(model string, sig signatureOptions) string {
	if sig.binding == "" || !gts1.Contains(c.jsonBody()) {
		return model
	}
	key := model + "\x00" + sig.binding
	if sig.noReplay {
		key += "\x00noreplay"
	}
	return key
}

// bodyFor is the client body as rt receives it: without gts1 values when
// its upstream cannot read them.
func (c *call) bodyFor(ctx context.Context, rt *typeRoute) []byte {
	if !gts1Client(c.ep.Protocol) || geminiUpstream(rt) || !gts1.Contains(c.jsonBody()) {
		return c.body
	}
	s := &c.conversion.gts1
	if s.stripped == nil || s.version != c.bodyVersion {
		b, err := convert.StripGTS1(c.body)
		if err != nil {
			slog.WarnContext(ctx, "gateway: strip gts1 values", "request_id", c.rid, "err", err)
			b = c.body
		}
		s.stripped, s.version = b, c.bodyVersion
	}
	return s.stripped
}

// retryRejectedSignature reports, during recovering, a Gemini 400
// rejecting a signature the request replayed to acct: the attempt runs once
// more on the account without replaying any. The rejection is no fault of
// the account and is not classified.
func (c *call) retryRejectedSignature(ctx context.Context, rt *typeRoute, acct *pluginv1.Account, status int, body []byte) bool {
	id := acct.GetId()
	s := &c.conversion.gts1
	if !c.recovery.armed || c.ep.Protocol != "anthropic.messages" || !geminiUpstream(rt) || s.noReplay[id] ||
		!gts1.Contains(c.jsonBody()) || !convert.SignatureRejected(status, body) {
		return false
	}
	if s.noReplay == nil {
		s.noReplay = map[int64]bool{}
	}
	s.noReplay[id] = true
	slog.InfoContext(ctx, "gateway: Gemini rejected a replayed thought signature, retrying once without signatures",
		"request_id", c.rid, "account", id)
	return true
}
