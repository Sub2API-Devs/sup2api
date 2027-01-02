package usage

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// hideUpstream removes upstream account details (account, account type,
// upstream protocol and conversion, who wrote the answer, the account's
// model mapping) from self-service views.
func (r *Record) hideUpstream() {
	r.hideAccount()
	r.AccountType, r.UpstreamProtocol, r.UpstreamModel, r.Conversion, r.AnswerSource = "", "", "", nil, ""
	// The error message is shown as recorded, 5xx included: self-service
	// views hide fields, they never rewrite values (user rule, 2026-11-02;
	// replaces SEC-L3's 5xx blanking).
}

// trailView is who reads usage records: it decides the attempt trail they
// see (CONTRACTS §98) and the filters they may use (parseFilter).
type trailView int

const (
	trailAccounts trailView = iota // an operator with account:read: as stored
	trailRefs                      // an operator without: account_ref instead of account_id
	trailSelf                      // the request's owner: each attempt's outcome and time
	// trailScoped is the account side (CONTRACTS §103.5): the outcome, time
	// and next step of each attempt, its account as stored and named when
	// the caller's scope reaches it, else as account_ref.
	trailScoped
)

// trailViewFor is the trail view of a usage view (seesAccounts).
func trailViewFor(self *int64, accounts bool) trailView {
	switch {
	case self != nil:
		return trailSelf
	case !accounts:
		return trailRefs
	}
	return trailAccounts
}

// shapeTrail leaves of the row's attempt trail what view may see and returns
// it; a trail that cannot be read goes (null) rather than unredacted.
// scoped names the trail's accounts the caller's scope reaches (trailScoped
// only). Where an account is hidden the same account keeps the same
// account_ref, so a retry on one account still reads as one.
func (r *Record) shapeTrail(view trailView, scoped map[int64]string) *core.AttemptTrail {
	var tr core.AttemptTrail
	if len(r.AttemptTrail) == 0 || json.Unmarshal(r.AttemptTrail, &tr) != nil || len(tr.Steps) == 0 {
		r.AttemptTrail = nil
		return nil
	}
	refs := map[int64]int{}
	ref := func(id int64) int {
		if _, ok := refs[id]; !ok {
			refs[id] = len(refs) + 1
		}
		return refs[id]
	}
	for i := range tr.Steps {
		st := &tr.Steps[i]
		switch view {
		case trailSelf:
			*st = core.AttemptStep{Status: st.Status, ErrorType: st.ErrorType, Ms: st.Ms}
		case trailRefs:
			st.AccountRef, st.AccountID, st.AccountName = ref(st.AccountID), 0, ""
		case trailScoped:
			out := core.AttemptStep{Status: st.Status, ErrorType: st.ErrorType, Ms: st.Ms, Next: st.Next}
			if name, ok := scoped[st.AccountID]; ok {
				out.AccountID, out.AccountName = st.AccountID, name
			} else {
				out.AccountRef = ref(st.AccountID)
			}
			*st = out
		}
	}
	r.AttemptTrail, _ = json.Marshal(&tr)
	return &tr
}

// hideAccount removes which account served the request. An operator who may
// not read accounts (no account:read) sees neither its id nor its name.
func (r *Record) hideAccount() { r.AccountID, r.AccountName = nil, "" }

// hideAccounts is hideAccount for a detail: the account goes from the record,
// from the hook decisions (a gateway.attempt hook's decision names its
// attempt's account) and from the settlement entry. Decisions that are not
// the array they should be go altogether rather than unredacted.
func (d *Detail) hideAccounts() {
	d.Record.hideAccount()
	d.HookDecisions = withoutAccountIDs(d.HookDecisions)
	if d.Settlement != nil {
		d.Settlement.AccountID = nil
	}
}

// withoutAccountIDs is the JSON array raw without the account_id of its items.
func withoutAccountIDs(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	if !gjson.ValidBytes(raw) {
		return nil
	}
	items := gjson.ParseBytes(raw)
	if items.Type == gjson.Null {
		return raw
	}
	if !items.IsArray() {
		return nil
	}
	for i := range items.Array() {
		out, err := sjson.DeleteBytes(raw, strconv.Itoa(i)+".account_id")
		if err != nil {
			return nil
		}
		raw = out
	}
	return raw
}

// Where usage_logs.billing_detail holds price expressions and their hashes:
// in the global price behind a custom rule (core.PricingTrace), at the top and
// in the detail of every additional or replacement component
// (AdditionalBillingDetail), and in the whole price rule of its
// core.PricedUsage under inputs. The upstream model a segment billed at the
// requested model was reported under goes with them (hideUpstream).
var (
	billingExpressionPaths    = []string{"inputs.pricing.base.expression", "inputs.pricing.base.expr_hash"}
	componentExpressionFields = append([]string{"expression_hash"}, prefixed("detail.", billingExpressionPaths)...)
	billingComponentFields    = map[string][]string{
		"additional": componentExpressionFields, "replacement": componentExpressionFields,
		"inputs.additional": {"Price"}, "inputs.replacement": {"Price"},
		"inputs.requested_model_segments": {"model"},
	}
)

func prefixed(prefix string, paths []string) []string {
	out := make([]string, len(paths))
	for i, path := range paths {
		out[i] = prefix + path
	}
	return out
}

// withoutExpressions is billing_detail without the price expressions and
// hashes in it, nor upstream models; what the amounts were computed from
// stays. A detail that
// cannot be read goes altogether rather than unredacted.
func withoutExpressions(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	if !gjson.ValidBytes(raw) {
		return nil
	}
	paths := slices.Clone(billingExpressionPaths)
	for list, fields := range billingComponentFields {
		for i := range gjson.GetBytes(raw, list).Array() {
			paths = append(paths, prefixed(list+"."+strconv.Itoa(i)+".", fields)...)
		}
	}
	for _, path := range paths {
		out, err := sjson.DeleteBytes(raw, path)
		if err != nil {
			return nil
		}
		raw = out
	}
	return raw
}

// redactForSelf leaves what the owner of the request may know about it
// (GET /me/usage/:id): what was asked, how it went and what it cost. The
// upstream side and the host's internals go: accounts, the plugin's version
// and what it said about the upstream, the sticky rule, the expression hash,
// (also where billing_detail repeats it, with the expression), the node,
// anomalies and the settlement entry. metrics stay whole: they are the usage
// facts the price was computed from, shown with the tokens.
func (d *Detail) redactForSelf() {
	d.Record.hideUpstream()
	d.hideAccounts()
	d.PluginVersion, d.StickyRule, d.ExprHash, d.NodeID = "", "", "", ""
	d.BillingDetail = withoutExpressions(d.BillingDetail)
	d.PluginDetail, d.Anomalies, d.Settlement = nil, nil, nil
}

// seesAccounts reports whether the caller may see the account of a usage
// record: operator views only, and only with account:read (CONTRACTS §66.5),
// like the accounts section of the overview.
func (s *Service) seesAccounts(ctx context.Context, self *int64) (bool, error) {
	if self != nil {
		return false, nil
	}
	return core.Can(ctx, s.Authz, "account:read")
}
