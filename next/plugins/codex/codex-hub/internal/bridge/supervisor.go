package bridge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	startupTimeout    = 10 * time.Second
	respawnBaseDelay  = 250 * time.Millisecond
	respawnMaxDelay   = 5 * time.Second
	healthyUptime     = 5 * time.Second
	unhealthyFailures = 3

	stdoutReadBufBytes = 64 * 1024
	maxStdoutLineBytes = 256 * 1024
)

var baseInheritedEnv = []string{
	"PATH", "PATHEXT", "HOME", "USER", "USERPROFILE",
	"APPDATA", "LOCALAPPDATA", "SYSTEMROOT", "WINDIR", "COMSPEC",
	"TEMP", "TMP", "TMPDIR", "LANG", "LC_ALL", "TZ",
	"SSL_CERT_FILE", "SSL_CERT_DIR", "CODEX_CA_CERTIFICATE",
}

type readyBanner struct {
	Network string `json:"network"`
	Addr    string `json:"addr"`
	Version string `json:"version"`
}

type endpointDesc struct {
	network string
	addr    string
	token   string
	version string
}

type bannerResult struct {
	banner readyBanner
	err    error
}

type supervisor struct {
	binPath      string
	argsPrefix   []string
	extraEnv     []string
	token        string
	sockDir      string
	sockPath     string
	onStdoutLine atomic.Pointer[func([]byte)]
	log          *slog.Logger

	endpoint   atomic.Pointer[endpointDesc]
	stopCtx    context.Context
	stopCancel context.CancelFunc
	respawnWG  sync.WaitGroup

	mu         sync.Mutex
	closed     bool
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	procDone   chan struct{}
	startedAt  time.Time
	failures   int
	lastErrMsg string
}

func startSupervisor(ctx context.Context, binPath string, cfg Config, log *slog.Logger) (*supervisor, error) {
	sockDir, sockPath := allocateUnixSocketPath()

	stopCtx, stopCancel := context.WithCancel(context.Background())
	s := &supervisor{
		binPath:    binPath,
		argsPrefix: cfg.ArgsPrefix,
		extraEnv:   append([]string(nil), cfg.ExtraInheritedEnv...),
		token:      randomHex(32),
		sockDir:    sockDir,
		sockPath:   sockPath,
		log:        log,
		stopCtx:    stopCtx,
		stopCancel: stopCancel,
	}
	s.setOnStdoutLine(cfg.OnStdoutLine)
	if err := s.spawnAndStore(ctx); err != nil {
		stopCancel()
		cleanupSocketDir(sockDir, sockPath)
		return nil, err
	}
	s.respawnWG.Add(1)
	go func() {
		defer s.respawnWG.Done()
		s.watchRespawn()
	}()
	return s, nil
}

func allocateUnixSocketPath() (dir, sock string) {
	if runtime.GOOS == "windows" {
		return "", ""
	}
	if envDir := strings.TrimSpace(os.Getenv("PLUGIN_UNIX_SOCKET_DIR")); envDir != "" {
		return "", uniquePluginUnixSocketPath(envDir)
	}
	tmpDir, err := os.MkdirTemp("", "cxhub-cli-*")
	if err != nil {
		return "", ""
	}
	_ = os.Chmod(tmpDir, 0o700)
	return tmpDir, filepath.Join(tmpDir, "codex.sock")
}

func uniquePluginUnixSocketPath(envDir string) string {
	return filepath.Join(envDir, fmt.Sprintf("cxh-%d-%s.sock", os.Getpid(), randomHex(4)))
}

func cleanupSocketDir(sockDir, sockPath string) {
	if sockPath != "" {
		_ = os.Remove(sockPath)
	}
	if sockDir != "" {
		_ = os.RemoveAll(sockDir)
	}
}

func (s *supervisor) currentEndpoint() *endpointDesc {
	if s == nil {
		return nil
	}
	return s.endpoint.Load()
}

func (s *supervisor) health() HealthStatus {
	ep := s.currentEndpoint()
	ver := ""
	if ep != nil {
		ver = ep.version
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return HealthStatus{Healthy: false, Mode: ModeCLI, Version: ver, Message: "codex helper bridge is closed"}
	}
	alive := s.procDone != nil && !isClosedChan(s.procDone)
	if !alive && s.failures >= unhealthyFailures {
		msg := "sub2api-codex-cli failed to respawn"
		if s.lastErrMsg != "" {
			msg += ": " + s.lastErrMsg
		}
		return HealthStatus{Healthy: false, Mode: ModeCLI, Version: ver, Message: msg}
	}
	return HealthStatus{Healthy: true, Mode: ModeCLI, Version: ver}
}

func (s *supervisor) close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.stopCancel()
	cmd1, stdin1, done1 := s.cmd, s.stdin, s.procDone
	s.cmd, s.stdin, s.procDone = nil, nil, nil
	s.mu.Unlock()

	terminateProc(cmd1, stdin1, done1)
	s.respawnWG.Wait()

	s.mu.Lock()
	cmd2, stdin2, done2 := s.cmd, s.stdin, s.procDone
	s.cmd, s.stdin, s.procDone = nil, nil, nil
	s.mu.Unlock()
	terminateProc(cmd2, stdin2, done2)

	cleanupSocketDir(s.sockDir, s.sockPath)
	return nil
}

func (s *supervisor) buildArgs() []string {
	prefix := s.argsPrefix
	if len(prefix) == 0 {
		prefix = []string{"serve"}
	}
	args := make([]string, 0, len(prefix)+2)
	args = append(args, prefix...)
	if s.sockPath != "" {
		_ = os.Remove(s.sockPath)
		return append(args, "--unix", s.sockPath)
	}
	return append(args, "--bind", "127.0.0.1:0")
}

func (s *supervisor) spawnAndStore(ctx context.Context) error {
	banner, err := s.spawnOnce(ctx)
	if err != nil {
		return err
	}
	netKind := resolveBannerNetwork(banner.Network, s.sockPath)
	s.endpoint.Store(&endpointDesc{
		network: netKind,
		addr:    strings.TrimSpace(banner.Addr),
		token:   s.token,
		version: strings.TrimSpace(banner.Version),
	})
	return nil
}

func resolveBannerNetwork(rawNetwork, sockPath string) string {
	netKind := strings.ToLower(strings.TrimSpace(rawNetwork))
	if netKind != "" {
		return netKind
	}
	if sockPath != "" {
		return "unix"
	}
	return "tcp"
}

func (s *supervisor) spawnOnce(ctx context.Context) (readyBanner, error) {
	cmd := exec.Command(s.binPath, s.buildArgs()...)
	cmd.Env = buildChildEnv(os.Environ(), s.extraEnv, BridgeTokenEnv, s.token)

	stdinPipe, stdoutPipe, stderrPipe, err := openCommandPipes(cmd)
	if err != nil {
		return readyBanner{}, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdinPipe.Close()
		_ = stdoutPipe.Close()
		_ = stderrPipe.Close()
		return readyBanner{}, fmt.Errorf("start sub2api-codex-cli %q: %w", s.binPath, err)
	}

	done := make(chan struct{})
	var pipeWG sync.WaitGroup
	pipeWG.Add(2)
	stderrTail := s.startStderrReader(stderrPipe, &pipeWG)
	readyCh := s.startStdoutReader(stdoutPipe, &pipeWG)
	go func() {
		pipeWG.Wait()
		_ = cmd.Wait()
		close(done)
	}()

	return s.awaitStartupBanner(ctx, cmd, stdinPipe, done, readyCh, stderrTail)
}

func (s *supervisor) awaitStartupBanner(
	ctx context.Context,
	cmd *exec.Cmd,
	stdinPipe io.WriteCloser,
	done chan struct{},
	readyCh <-chan bannerResult,
	stderrTail *tailBuffer,
) (readyBanner, error) {
	waitCtx, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()

	select {
	case res := <-readyCh:
		if res.err != nil {
			killProcessAndWait(cmd, stdinPipe, done)
			if tail := stderrTail.text(); tail != "" {
				return readyBanner{}, fmt.Errorf("%w (stderr: %s)", res.err, tail)
			}
			return readyBanner{}, res.err
		}
		return res.banner, s.commitStartedProc(cmd, stdinPipe, done)
	case <-waitCtx.Done():
		killProcessAndWait(cmd, stdinPipe, done)
		return readyBanner{}, fmt.Errorf("timed out waiting for sub2api-codex-cli startup: %w", waitCtx.Err())
	}
}

func (s *supervisor) commitStartedProc(cmd *exec.Cmd, stdinPipe io.WriteCloser, done chan struct{}) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		terminateProc(cmd, stdinPipe, done)
		return errors.New("bridge closed during startup")
	}
	s.cmd, s.stdin, s.procDone = cmd, stdinPipe, done
	s.startedAt = time.Now()
	s.failures = 0
	s.lastErrMsg = ""
	s.mu.Unlock()
	return nil
}
