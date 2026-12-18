// Command fpcapture records the network fingerprint of an HTTP/WebSocket
// client (the official Codex CLI, or our sub2api-codex-cli helper) and
// compares two recordings.
//
//	fpcapture ca -dir DIR
//	    create (or reuse) the self-signed CA in DIR and print the path of
//	    ca.pem, what the client must trust (CODEX_CA_CERTIFICATE).
//	fpcapture capture -ca DIR -upstream http://127.0.0.1:8080 -out cap.json
//	    [-tls :443] [-connect :3128] [-socks :1080] [-socks-user u:p]
//	    [-label NAME] [-client NAME]
//	    terminates TLS for whatever name the client asks for, records the
//	    ClientHello (JA3/JA4, extensions, key_share, ALPN, SNI), every
//	    HTTP/1.1 request (head bytes, header order and case, body encoding,
//	    zstd frame layout, JSON key order, client_metadata key set) and every
//	    WebSocket frame header (FIN, RSV1, opcode, mask, length form,
//	    fragmentation, ping/pong/close), and relays it all, byte for byte, to
//	    the upstream. -connect and -socks listen as an HTTP CONNECT and a
//	    SOCKS5 proxy whose tunnels are captured the same way. The capture
//	    file is rewritten after every connection and on SIGINT/SIGTERM. No
//	    token, cookie value, key or salted id is written: only their shape.
//	fpcapture compare [-ignore a,b] [-json] golden.json candidate.json
//	    compares two captures feature by feature and prints the differences;
//	    exit status 1 when there are any. Keys, tokens, timestamps and salted
//	    ids are never compared (only their shape); client_metadata is
//	    compared as a key set.
//	    -only keeps the connections whose key contains a string (e.g.
//	    /backend-api/codex/responses); JA4s listed in the golden's
//	    tls_extension_order_random (or -order-random-ja4) are compared by
//	    extension set, not order. Cookie names are compared as a set (the
//	    official cookie store's order is random per process).
//	fpcapture annotate cap.json...
//	    finds the JA4s whose extension order differs between connections
//	    across the given captures and records them in each.
//	fpcapture summary cap.json
//	    prints the key fingerprints of a capture.
//	fpcapture hello [-hex HEX | FILE]
//	    parses a ClientHello (TLS record bytes, hex) and prints its features.
//	fpcapture mocklog <requests.json
//	    prints mock-upstream's request log without headers or bodies.
//	fpcapture lo-up
//	    brings up lo in a fresh network namespace (Linux; golden/capture.sh).
package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "ca":
		err = cmdCA(os.Args[2:])
	case "capture":
		err = cmdCapture(os.Args[2:])
	case "compare":
		var n int
		n, err = cmdCompare(os.Args[2:], os.Stdout)
		if err == nil && n > 0 {
			os.Exit(1)
		}
	case "annotate":
		err = cmdAnnotate(os.Args[2:], os.Stdout)
	case "summary":
		err = cmdSummary(os.Args[2:], os.Stdout)
	case "hello":
		err = cmdHello(os.Args[2:], os.Stdout)
	case "lo-up":
		err = loUp()
	case "mocklog":
		err = cmdMockLog(os.Stdin, os.Stdout)
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fpcapture:", err)
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: fpcapture ca|capture|compare|annotate|summary|hello|mocklog|lo-up [flags] (see go doc)")
	os.Exit(2)
}

func cmdCA(args []string) error {
	fs := flag.NewFlagSet("ca", flag.ExitOnError)
	dir := fs.String("dir", "fpcapture-ca", "CA directory")
	_ = fs.Parse(args)
	if _, _, err := loadOrCreateCA(*dir); err != nil {
		return err
	}
	abs, _ := filepath.Abs(filepath.Join(*dir, "ca.pem"))
	fmt.Println(abs)
	return nil
}

func cmdCapture(args []string) error {
	fs := flag.NewFlagSet("capture", flag.ExitOnError)
	caDir := fs.String("ca", "fpcapture-ca", "CA directory (created when missing)")
	up := fs.String("upstream", "http://127.0.0.1:8080", "where requests are relayed (http:// or https://, certificate not checked)")
	out := fs.String("out", "capture.json", "capture file")
	tlsAddr := fs.String("tls", "", "direct listener (TLS or plain HTTP), e.g. 127.0.0.1:443")
	connectAddr := fs.String("connect", "", "HTTP CONNECT proxy listener")
	socksAddr := fs.String("socks", "", "SOCKS5 proxy listener")
	socksUser := fs.String("socks-user", "", "user:password the SOCKS5 listener requires (empty: no authentication)")
	label := fs.String("label", "", "scenario label written into the capture")
	client := fs.String("client", "", "client name and version written into the capture")
	_ = fs.Parse(args)
	u, err := url.Parse(*up)
	if err != nil || u.Host == "" {
		return fmt.Errorf("bad -upstream %q", *up)
	}
	issuer, err := newIssuer(*caDir)
	if err != nil {
		return err
	}
	c := newCapturer(*out, issuer, u)
	c.capture.Label, c.capture.Client = *label, *client
	if *socksUser != "" {
		user, pass, _ := strings.Cut(*socksUser, ":")
		c.socks = socksAuth{user: user, pass: pass}
	}
	listeners := 0
	for _, l := range []struct{ addr, via string }{{*tlsAddr, "direct"}, {*connectAddr, "connect"}, {*socksAddr, "socks5"}} {
		if l.addr == "" {
			continue
		}
		ln, err := net.Listen("tcp", l.addr)
		if err != nil {
			return err
		}
		log.Printf("fpcapture: %s listener on %s", l.via, ln.Addr())
		go c.serve(ln, l.via)
		listeners++
	}
	if listeners == 0 {
		return errors.New("no listener: give -tls, -connect or -socks")
	}
	c.flush()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig
	c.flush()
	return nil
}

func readCapture(path string) (*Capture, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Capture
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

func cmdCompare(args []string, w io.Writer) (int, error) {
	fs := flag.NewFlagSet("compare", flag.ExitOnError)
	ignore := fs.String("ignore", "", "comma-separated path substrings to ignore (e.g. header[user-agent])")
	asJSON := fs.Bool("json", false, "print the differences as JSON")
	input := fs.Bool("input-items", false, "also compare the number of input items")
	anyVia := fs.Bool("any-via", false, "match connections regardless of how they reached the proxy (direct, CONNECT, SOCKS5)")
	only := fs.String("only", "", "comma-separated: compare only connections whose key (via METHOD PATH [ws]) contains one of these")
	socksHTTP := fs.Bool("socks-http-proxy", false, "through the SOCKS listener, accept a candidate SOCKS5 handshake where the golden sent HTTP CONNECT (the official HTTP client has no SOCKS; upstream-invisible)")
	random := fs.String("order-random-ja4", "", "comma-separated JA4s whose extension order is random per connection (besides the golden's annotation)")
	_ = fs.Parse(args)
	if fs.NArg() != 2 {
		return 0, errors.New("compare needs golden.json candidate.json")
	}
	g, err := readCapture(fs.Arg(0))
	if err != nil {
		return 0, err
	}
	c, err := readCapture(fs.Arg(1))
	if err != nil {
		return 0, err
	}
	opts := compareOpts{ignore: strings.Split(*ignore, ","), bodyInput: *input, anyVia: *anyVia, orderRandom: map[string]bool{}, socksHTTPProxy: *socksHTTP}
	if *only != "" {
		opts.only = strings.Split(*only, ",")
	}
	for _, j := range strings.Split(*random, ",") {
		if j != "" {
			opts.orderRandom[j] = true
		}
	}
	diffs := Compare(g, c, opts)
	if *asJSON {
		if diffs == nil {
			diffs = []Diff{}
		}
		b, _ := json.MarshalIndent(diffs, "", "  ")
		fmt.Fprintln(w, string(b))
		return len(diffs), nil
	}
	for _, d := range diffs {
		fmt.Fprintf(w, "%s\n    golden:    %s\n    candidate: %s\n", d.Path, d.Golden, d.Candidate)
	}
	fmt.Fprintf(w, "%d difference(s)\n", len(diffs))
	return len(diffs), nil
}

func cmdAnnotate(args []string, w io.Writer) error {
	if len(args) == 0 {
		return errors.New("annotate needs capture files")
	}
	caps := make([]*Capture, len(args))
	for i, p := range args {
		c, err := readCapture(p)
		if err != nil {
			return err
		}
		caps[i] = c
	}
	random := Annotate(caps)
	for i, p := range args {
		b, err := json.MarshalIndent(caps[i], "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(p, append(b, '\n'), 0o644); err != nil {
			return err
		}
	}
	fmt.Fprintf(w, "extension order random per connection: %v\n", random)
	return nil
}

func cmdHello(args []string, w io.Writer) error {
	fs := flag.NewFlagSet("hello", flag.ExitOnError)
	hexArg := fs.String("hex", "", "ClientHello record bytes as hex")
	_ = fs.Parse(args)
	s := *hexArg
	if s == "" {
		if fs.NArg() != 1 {
			return errors.New("hello needs -hex or a file")
		}
		b, err := os.ReadFile(fs.Arg(0))
		if err != nil {
			return err
		}
		s = string(b)
	}
	raw, err := hex.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return err
	}
	ch, err := ParseRecords(raw)
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(ch, "", "  ")
	fmt.Fprintln(w, string(b))
	return nil
}

func cmdSummary(args []string, w io.Writer) error {
	if len(args) != 1 {
		return errors.New("summary needs a capture file")
	}
	c, err := readCapture(args[0])
	if err != nil {
		return err
	}
	Summarize(c, w)
	return nil
}
