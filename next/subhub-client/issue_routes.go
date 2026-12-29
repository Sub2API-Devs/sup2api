package subhubclient

import (
	"context"
	"slices"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// IssueSummaryRoutePath is the console route HandleIssueSummary serves.
const IssueSummaryRoutePath = "/issue/summary"

// AccountBatchRequest is the body of a route that reads many accounts.
type AccountBatchRequest struct {
	AccountIDs []int64 `json:"account_ids"`
}

// IssueSummaryResponse is the answer of HandleIssueSummary: the issues of those
// accounts that have one, by account id.
type IssueSummaryResponse struct {
	Accounts map[int64]AccountIssue `json:"accounts"`
}

// ReadAccountBatch returns the accounts a summary route is asked for, each
// once, when the caller may read all of them.
func (c *Client) ReadAccountBatch(ctx context.Context, req *pluginv1.HTTPRequest) ([]int64, *pluginv1.HTTPResponse) {
	if bad := c.SignedIn(req); bad != nil {
		return nil, bad
	}
	var in AccountBatchRequest
	if bad := decodeOptionalJSON(req, &in); bad != nil {
		return nil, bad
	}
	if len(in.AccountIDs) > manifest.MaxAccountBatch {
		return nil, pluginsdk.BadRequest("account_ids", "too_many", "too many account_ids / 单次请求的账号数量超出上限")
	}
	var ids []int64
	for _, id := range in.AccountIDs {
		if id > 0 && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil // no account is touched
	}
	return ids, pluginsdk.RequireAccounts(ctx, c.Host(), req, manifest.AccountsRead, ids...)
}

// HandleIssueSummary answers which of the accounts have an issue, for the
// badges of the account list. more, when set, returns those the platform knows
// from elsewhere of the accounts Issues has none of.
func (c *Client) HandleIssueSummary(ctx context.Context, req *pluginv1.HTTPRequest, more func(ctx context.Context, accountIDs []int64) map[int64]AccountIssue) (*pluginv1.HTTPResponse, error) {
	ids, bad := c.ReadAccountBatch(ctx, req)
	if bad != nil {
		return bad, nil
	}
	issues, err := c.Issues.GetIssuesMany(ctx, ids)
	if err != nil && len(issues) == 0 {
		return pluginsdk.Unavailable("cannot read the account issues / 读取账号异常信息失败: " + err.Error()), nil
	}
	missing := slices.DeleteFunc(ids, func(id int64) bool { _, ok := issues[id]; return ok })
	if more != nil && len(missing) > 0 {
		for id, issue := range more(ctx, missing) {
			issues[id] = issue
		}
	}
	return pluginsdk.DataResponse(IssueSummaryResponse{Accounts: issues}), nil
}
