package bridgetest

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
)

// FakeCLI describes a stand-in helper executable. A Hub's end-to-end tests build a two-line main around Run and pass
// it through the CLI_BIN variable, which exercises the real process supervision.
type FakeCLI struct {
	TokenEnv string // environment variable carrying the bridge token
	Version  string // reported in the ready banner
	Options  Options
	Stdin    io.Reader // os.Stdin when nil
	Stdout   io.Writer // os.Stdout when nil
}

// Run implements "serve [--unix PATH | --bind ADDR]" until stdin reaches EOF, which is how a Hub stops its helper.
func (f FakeCLI) Run(args []string) error {
	if len(args) == 0 || args[0] != "serve" {
		return errors.New("usage: serve [--unix PATH | --bind ADDR]")
	}
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	unixPath := flags.String("unix", "", "Unix socket path")
	bind := flags.String("bind", "127.0.0.1:0", "loopback TCP address")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	token := os.Getenv(f.TokenEnv)
	if len(token) < 16 {
		return fmt.Errorf("%s must be set to at least 16 characters", f.TokenEnv)
	}
	network, addr := "tcp", *bind
	if *unixPath != "" {
		network, addr = "unix", *unixPath
	}
	lis, err := net.Listen(network, addr)
	if err != nil {
		return err
	}
	stdin, out := f.Stdin, &lineWriter{w: f.Stdout}
	if stdin == nil {
		stdin = os.Stdin
	}
	if out.w == nil {
		out.w = os.Stdout
	}
	banner, _ := json.Marshal(map[string]string{"network": network, "addr": lis.Addr().String(), "version": f.Version})
	out.writeLine(banner)

	handler := NewHandler(token, out.writeLine, f.Options)
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(lis) }()
	_, _ = io.Copy(io.Discard, stdin)
	handler.Close()
	return srv.Close()
}

type lineWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (w *lineWriter) writeLine(line []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, _ = w.w.Write(append(line, '\n'))
}
