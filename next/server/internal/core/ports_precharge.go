package core

import "context"

// RequestPrecharger admits a request on its estimate before any upstream
// traffic: the estimate is priced and checked against the cached balance,
// and nothing is reserved or written (CONTRACTS §165). The request is billed
// once, after it finished (UsageBiller).
type RequestPrecharger interface {
	PreConsumeTokens(context.Context) (int64, error)
	Precharge(context.Context, *UsageRecord) error
}
