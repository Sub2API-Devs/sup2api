// Command fakecli is a drop-in for `sub2api-codex-cli serve` built on bridgetest. End-to-end tests without a Rust
// toolchain pass it to codex-hub through CODEX_HUB_CLI_BIN to exercise the real process supervision.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sync"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/bridge"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/bridge/bridgetest"
)

const version = "0.180.0-fakecli"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "fakecli:", err)
		os.Exit(1)
	}
}

// run serves until stdin reaches EOF, which is how codex-hub stops its helper.
func run(args []string) error {
	if len(args) == 0 || args[0] != "serve" {
		return fmt.Errorf("usage: fakecli serve [--unix PATH | --bind ADDR]")
	}
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	unixPath := flags.String("unix", "", "Unix socket path")
	bind := flags.String("bind", "127.0.0.1:0", "loopback TCP address")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	token := os.Getenv(bridge.BridgeTokenEnv)
	if len(token) < 16 {
		return fmt.Errorf("%s must be set to at least 16 characters", bridge.BridgeTokenEnv)
	}
	network, addr := "tcp", *bind
	if *unixPath != "" {
		network, addr = "unix", *unixPath
	}
	lis, err := net.Listen(network, addr)
	if err != nil {
		return err
	}
	out := &lineWriter{}
	banner, _ := json.Marshal(map[string]string{"network": network, "addr": lis.Addr().String(), "version": version})
	out.writeLine(banner)

	handler := bridgetest.NewHandler(token, out.writeLine)
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(lis) }()
	_, _ = io.Copy(io.Discard, os.Stdin)
	handler.Close()
	return srv.Close()
}

type lineWriter struct{ mu sync.Mutex }

func (w *lineWriter) writeLine(line []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, _ = os.Stdout.Write(append(line, '\n'))
}
