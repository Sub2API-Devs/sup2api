package testutil

import (
	"bytes"
	"context"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// LossyRedis is a client of the server in opts that loses the answers of the
// next scripts that ran, as many as the returned counter holds. It retries
// opts.MaxRetries times, almost without backoff.
func LossyRedis(t testing.TB, opts *redis.Options) (*redis.Client, *atomic.Int32) {
	t.Helper()
	lose, lossy := &atomic.Int32{}, *opts
	lossy.MinRetryBackoff, lossy.MaxRetryBackoff = time.Millisecond, time.Millisecond
	lossy.Dialer = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &lossyConn{Conn: conn, lose: lose}, nil
	}
	rdb := redis.NewClient(&lossy)
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb, lose
}

// lossyConn loses the answers of the next lose scripts that ran: Redis did
// the work, the client reads a timeout, now and whenever it reads that
// connection again.
type lossyConn struct {
	net.Conn
	lose         *atomic.Int32
	script, lost bool
}

func (c *lossyConn) Write(b []byte) (int, error) {
	c.script = bytes.Contains(b, []byte("\r\neval"))
	return c.Conn.Write(b)
}

func (c *lossyConn) Read(b []byte) (int, error) {
	if c.lost {
		return 0, os.ErrDeadlineExceeded
	}
	n, err := c.Conn.Read(b)
	// An error answer (NOSCRIPT) ran nothing: it goes through.
	if err == nil && c.script && b[0] != '-' && c.lose.Add(-1) >= 0 {
		c.lost = true
		return 0, os.ErrDeadlineExceeded
	}
	return n, err
}
