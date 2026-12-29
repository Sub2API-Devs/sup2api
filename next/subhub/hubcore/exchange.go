package hubcore

import (
	"context"
	"io"
	"net/http"
	"time"
)

// Exchange is one prepared upstream call. Exactly one of Upstream and CustomExecutor is set.
type Exchange struct {
	// Upstream is sent through the Hub's transport (the supervised helper).
	Upstream *OutboundHTTPRequest
	// CustomExecutor runs the call with the platform's own engine instead.
	CustomExecutor CustomExecutor
	// StreamFilter rewrites or checks the answer; nil passes the bytes through untouched.
	StreamFilter StreamFilter
	// OnComplete is always called exactly once when the exchange ends, whatever its outcome.
	OnComplete func(ExchangeResult)
}

// OutboundHTTPRequest is an upstream HTTP request with its headers in wire order.
type OutboundHTTPRequest struct {
	AccountID       int64
	ProxyURL        string
	Method          string
	URL             string
	Headers         []HeaderPair
	Body            []byte
	FollowRedirects bool
}

// CustomExecutor runs an exchange that is not a plain HTTP request. The answer's body is closed by the caller.
type CustomExecutor interface {
	Execute(ctx context.Context) (*http.Response, error)
}

// StreamFilter copies an upstream answer from src to dst, changing or validating it on the way.
type StreamFilter interface {
	Transform(ctx context.Context, status int, header http.Header, src io.Reader, dst io.Writer) error
}

// ExchangeResult is how an exchange ended. Completed is true only after a full answer: a stream cut before its
// terminal event is a failure even though its status was 200.
type ExchangeResult struct {
	Status    int
	Header    http.Header
	Completed bool
	Err       error
	Duration  time.Duration
}
