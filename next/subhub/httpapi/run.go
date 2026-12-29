package httpapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/subhub/config"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

const (
	drainTimeout        = 15 * time.Second // for the calls still running
	closeTimeout        = 10 * time.Second // for Closers, whatever the calls took
	leaseReleaseTimeout = 3 * time.Second
	readHeaderTimeout   = 15 * time.Second
	idleTimeout         = 120 * time.Second
	maxHeaderBytes      = 256 << 10
)

// Process is the lifetime of a Hub process. Its context ends on SIGINT or SIGTERM, or when Fence is called.
type Process struct {
	context.Context
	fence context.CancelCauseFunc
	stop  context.CancelFunc
}

// NewProcess starts listening for termination signals until Stop.
func NewProcess() *Process {
	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	ctx, fence := context.WithCancelCause(sigCtx)
	return &Process{Context: ctx, fence: fence, stop: stop}
}

// Fence ends the process because of err, e.g. the loss of the singleton lease. RunServer then returns err.
func (p *Process) Fence(err error) { p.fence(err) }

// Stop releases the signal handler.
func (p *Process) Stop() {
	p.fence(nil)
	p.stop()
}

// AcquireSingletonLease takes the single-instance lease of the Hub cfg belongs to and fences proc when it is lost.
// The guard is nil when the configuration turns the lease off. ctx bounds the start only.
func AcquireSingletonLease(ctx context.Context, proc *Process, vk *valkey.Client, cfg *config.Config, log *slog.Logger) (*valkey.SingletonLeaseGuard, error) {
	return vk.AcquireSingletonLeaseIfEnabled(ctx, cfg.IgnoreSingletonLease, log, proc.Fence)
}

// Closer is one shutdown step.
type Closer struct {
	Name  string
	Close func(ctx context.Context) error
}

// CloseFunc adapts a Close method without a context.
func CloseFunc(name string, closeFn func() error) Closer {
	return Closer{Name: name, Close: func(context.Context) error { return closeFn() }}
}

// RunOptions configures RunServer.
type RunOptions struct {
	ServiceName string
	Addr        string
	Handler     http.Handler
	Logger      *slog.Logger
	LogAttrs    []any // added to the "listening" log line
	// Closers run in order once the HTTP server has stopped: the API (sessions, background tasks), the engine, the
	// bridge, then the store.
	Closers []Closer
	// Lease is released after Closers, when nothing of this instance is left running, and Valkey is closed last.
	// Both may be nil.
	Lease  *valkey.SingletonLeaseGuard
	Valkey *valkey.Client
}

// RunServer serves until proc ends or the listener fails, then shuts everything down in order. After a signal the
// running calls may finish; a fenced process breaks them off, for another instance may already use the same accounts.
// It returns the listener's error or the reason proc was fenced; a clean stop, even one with shutdown warnings, returns nil. From
// this call on it owns everything in opts.
func RunServer(proc *Process, opts RunOptions) error {
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	srv := &http.Server{
		Addr:              opts.Addr,
		Handler:           opts.Handler,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
	}
	serveErr, fenceErr := serve(proc, srv, opts, log)
	shutdown(srv, opts, log, cmp.Or(serveErr, fenceErr) == nil)
	return cmp.Or(serveErr, fenceErr)
}

func serve(proc *Process, srv *http.Server, opts RunOptions, log *slog.Logger) (serveErr, fenceErr error) {
	listener, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		log.Error(opts.ServiceName+" HTTP server failed", "error", err.Error())
		return err, nil
	}
	log.Info(opts.ServiceName+" listening", append([]any{"addr", listener.Addr().String()}, opts.LogAttrs...)...)
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(listener) }()
	select {
	case err := <-failed:
		log.Error(opts.ServiceName+" HTTP server failed", "error", err.Error())
		return err, nil
	case <-proc.Done():
	}
	if cause := context.Cause(proc); cause != nil && !errors.Is(cause, context.Canceled) {
		log.Error(opts.ServiceName+" fenced, shutting down at once", "cause", cause.Error())
		return nil, cause
	}
	log.Info(opts.ServiceName + " shutting down on signal")
	return nil, nil
}

func shutdown(srv *http.Server, opts RunOptions, log *slog.Logger, drain bool) {
	var errs []error
	record := func(name string, err error) {
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	record("http", stopHTTP(srv, drain))
	ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	for _, closer := range opts.Closers {
		record(closer.Name, closer.Close(ctx))
	}
	if opts.Lease != nil {
		// Its own deadline: a slow shutdown must still hand the lease over.
		releaseCtx, releaseCancel := context.WithTimeout(context.Background(), leaseReleaseTimeout)
		record("lease", opts.Lease.Release(releaseCtx))
		releaseCancel()
	}
	if opts.Valkey != nil {
		record("valkey", opts.Valkey.Close())
	}
	if err := errors.Join(errs...); err != nil {
		log.Warn(opts.ServiceName+" shutdown completed with warnings", "error", err.Error())
		return
	}
	log.Info(opts.ServiceName + " shutdown complete")
}

// stopHTTP closes the listener and all connections, after the running calls have ended when drain is set.
func stopHTTP(srv *http.Server, drain bool) error {
	if !drain {
		return srv.Close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), drainTimeout)
	defer cancel()
	err := srv.Shutdown(ctx)
	if err == nil {
		return nil
	}
	return errors.Join(fmt.Errorf("calls still running after %s were broken off: %w", drainTimeout, err), srv.Close())
}
