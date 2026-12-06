package main

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"sync"
	"time"
)

// capturer accepts client connections (directly, or after an HTTP CONNECT
// or SOCKS5 handshake), terminates TLS with a certificate for the SNI the
// client asked for, records everything as features and relays the
// requests, byte for byte, to the upstream (the mock).
type capturer struct {
	mu       sync.Mutex
	flushMu  sync.Mutex
	capture  *Capture
	out      string
	issuer   *certIssuer
	upstream *url.URL
	socks    socksAuth
}

func newCapturer(out string, issuer *certIssuer, upstream *url.URL) *capturer {
	return &capturer{capture: &Capture{Tool: "fpcapture", Format: captureFormat, Connections: []*Conn{}},
		out: out, issuer: issuer, upstream: upstream}
}

func (c *capturer) newConn(via string) *Conn {
	c.mu.Lock()
	defer c.mu.Unlock()
	conn := &Conn{Seq: len(c.capture.Connections) + 1, Via: via, Exchanges: []*Exchange{}}
	c.capture.Connections = append(c.capture.Connections, conn)
	return conn
}

// flush writes the capture file (atomically: temp file and rename).
func (c *capturer) flush() {
	c.flushMu.Lock()
	defer c.flushMu.Unlock()
	c.mu.Lock()
	b, err := json.MarshalIndent(c.capture, "", "  ")
	c.mu.Unlock()
	if err != nil {
		log.Printf("fpcapture: marshal: %v", err)
		return
	}
	tmp := c.out + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		log.Printf("fpcapture: write: %v", err)
		return
	}
	if err := os.Rename(tmp, c.out); err != nil {
		log.Printf("fpcapture: rename: %v", err)
	}
}

func (c *capturer) serve(ln net.Listener, via string) {
	for {
		raw, err := ln.Accept()
		if err != nil {
			return
		}
		go c.handle(raw, via)
	}
}

// handle runs one client connection to its end.
func (c *capturer) handle(raw net.Conn, via string) {
	conn := c.newConn(via)
	defer c.flush()
	defer raw.Close()
	br := bufio.NewReaderSize(raw, 64<<10)
	switch via {
	case "connect":
		hs, err := proxyConnect(br, raw)
		c.setProxy(conn, hs, err)
		if err != nil {
			return
		}
	case "socks5":
		// A client that has no SOCKS support (the official Codex CLI's HTTP
		// client given socks5h:// in HTTPS_PROXY) sends an HTTP CONNECT to
		// the SOCKS port; it is served, and recorded as kind "connect".
		if b, err := br.Peek(1); err == nil && b[0] != 5 {
			hs, err := proxyConnect(br, raw)
			c.setProxy(conn, hs, err)
			if err != nil {
				return
			}
			break
		}
		hs, err := c.socks.handshake(br, raw)
		c.setProxy(conn, hs, err)
		if err != nil {
			return
		}
	}
	first, err := br.Peek(1)
	if err != nil {
		c.fail(conn, fmt.Errorf("no data: %w", err))
		return
	}
	tracker := &recordTracker{r: br}
	var client net.Conn
	var clientBR *bufio.Reader
	if first[0] == 0x16 {
		helloRaw, hello, err := ReadClientHello(tracker)
		c.mu.Lock()
		conn.TLS = hello
		c.mu.Unlock()
		if err != nil {
			c.fail(conn, fmt.Errorf("ClientHello: %w", err))
			return
		}
		tlsConn := tls.Server(&replayConn{Conn: raw, r: io.MultiReader(bytes.NewReader(helloRaw), tracker)},
			&tls.Config{GetCertificate: c.issuer.get, MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}})
		if err := tlsConn.Handshake(); err != nil {
			c.fail(conn, fmt.Errorf("TLS handshake: %w", err))
			return
		}
		st := tlsConn.ConnectionState()
		c.mu.Lock()
		conn.TLSNeg = &TLSNegotiated{Version: tls.VersionName(st.Version), CipherSuite: tls.CipherSuiteName(st.CipherSuite),
			ALPN: st.NegotiatedProtocol, Resumed: st.DidResume}
		c.mu.Unlock()
		client, clientBR = tlsConn, bufio.NewReaderSize(tlsConn, 64<<10)
		defer func() {
			c.mu.Lock()
			if conn.End != nil {
				conn.End.TailRecords, conn.End.CloseNotify = tracker.tail(st.Version)
			}
			c.mu.Unlock()
		}()
	} else {
		c.mu.Lock()
		conn.Plain = true
		c.mu.Unlock()
		client, clientBR = &replayConn{Conn: raw, r: br}, br
	}
	c.relayHTTP(conn, client, clientBR)
}

func (c *capturer) setProxy(conn *Conn, hs *ProxyHS, err error) {
	c.mu.Lock()
	conn.Proxy = hs
	c.mu.Unlock()
	if err != nil {
		c.fail(conn, fmt.Errorf("proxy handshake: %w", err))
	}
}

func (c *capturer) fail(conn *Conn, err error) {
	c.mu.Lock()
	conn.Error = err.Error()
	c.mu.Unlock()
}

func (c *capturer) end(conn *Conn, closer string) {
	c.mu.Lock()
	if conn.End == nil {
		conn.End = &ConnEnd{FirstCloser: closer}
	}
	c.mu.Unlock()
}

// relayHTTP reads requests from the client and relays them to the upstream
// over one upstream connection, until either side ends or a WebSocket
// session over the connection ends.
func (c *capturer) relayHTTP(conn *Conn, client net.Conn, cbr *bufio.Reader) {
	var up net.Conn
	var ubr *bufio.Reader
	defer func() {
		if up != nil {
			up.Close()
		}
	}()
	for seq := 1; ; seq++ {
		req, err := readRawRequest(cbr)
		if err != nil {
			if err != io.EOF {
				c.fail(conn, fmt.Errorf("read request: %w", err))
			}
			c.end(conn, "client")
			return
		}
		ex := exchangeOf(seq, req)
		c.mu.Lock()
		conn.Exchanges = append(conn.Exchanges, ex)
		c.mu.Unlock()
		if up == nil {
			if up, err = c.dialUpstream(); err != nil {
				c.fail(conn, fmt.Errorf("dial upstream: %w", err))
				return
			}
			ubr = bufio.NewReaderSize(up, 64<<10)
		}
		if _, err := up.Write(req.wire); err != nil {
			c.fail(conn, fmt.Errorf("write upstream: %w", err))
			return
		}
		resp, err := http.ReadResponse(ubr, &http.Request{Method: req.method})
		if err != nil {
			c.fail(conn, fmt.Errorf("read upstream response: %w", err))
			c.end(conn, "proxy")
			return
		}
		c.mu.Lock()
		ex.Status, ex.RespHeaders = resp.StatusCode, responseHeaders(resp.Header)
		c.mu.Unlock()
		if resp.StatusCode == http.StatusSwitchingProtocols {
			if err := resp.Write(client); err != nil {
				c.fail(conn, err)
				return
			}
			c.relayWebSocket(conn, ex, req, resp, client, cbr, up, ubr)
			return
		}
		werr := resp.Write(client)
		resp.Body.Close()
		if werr != nil {
			c.fail(conn, fmt.Errorf("write client: %w", werr))
			c.end(conn, "client")
			return
		}
		if resp.Close {
			c.end(conn, "proxy")
			return
		}
	}
}

func responseHeaders(h http.Header) []Header {
	names := make([]string, 0, len(h))
	for k := range h {
		names = append(names, k)
	}
	sort.Strings(names)
	var out []Header
	for _, k := range names {
		for _, v := range h[k] {
			out = append(out, headerOf(k, v))
		}
	}
	return out
}

func (c *capturer) dialUpstream() (net.Conn, error) {
	switch c.upstream.Scheme {
	case "https":
		return tls.Dial("tcp", c.upstream.Host, &tls.Config{InsecureSkipVerify: true, ServerName: "chatgpt.com"}) //nolint:gosec // the local mock
	default:
		return net.DialTimeout("tcp", c.upstream.Host, 10*time.Second)
	}
}

// relayWebSocket relays frames both ways after a 101, recording each.
func (c *capturer) relayWebSocket(conn *Conn, ex *Exchange, req *rawRequest, resp *http.Response,
	client net.Conn, cbr *bufio.Reader, up net.Conn, ubr *bufio.Reader) {
	ws := &WSSession{OfferedExtensions: req.header("Sec-WebSocket-Extensions"),
		AcceptedExtensions: resp.Header.Get("Sec-WebSocket-Extensions"), Frames: []WSFrame{}, Messages: []WSMessage{}, Controls: []string{}}
	c.mu.Lock()
	ex.WS = ws
	c.mu.Unlock()
	c2sP, s2cP := parseDeflate(ws.AcceptedExtensions)
	start := time.Now()
	var wg sync.WaitGroup
	firstDone := make(chan string, 2)
	pump := func(dir string, src *bufio.Reader, dst net.Conn, params deflateParams, endField *string, closeDst func()) {
		defer wg.Done()
		asm := &assembler{dir: dir, inflate: &inflater{params: params}}
		sawClose := false
		for {
			f, err := readFrame(src)
			if err != nil {
				end := "eof"
				switch {
				case errors.Is(err, net.ErrClosed):
					end = "closed-by-capture"
				case err != io.EOF:
					end = "error: " + err.Error()
				}
				if sawClose {
					end = "close-frame then " + end
				}
				c.mu.Lock()
				*endField = end
				c.mu.Unlock()
				firstDone <- dir
				closeDst()
				return
			}
			f.hdr.Dir = dir
			f.hdr.AtMS = float64(time.Since(start).Microseconds()) / 1000
			msg := asm.add(f)
			c.mu.Lock()
			ws.Frames = append(ws.Frames, f.hdr)
			if msg != nil {
				ws.Messages = append(ws.Messages, *msg)
				ws.Controls = append(ws.Controls, dir+" "+msg.Opcode)
			}
			c.mu.Unlock()
			if f.opcode == 8 {
				sawClose = true
			}
			if _, err := dst.Write(f.wire); err != nil {
				firstDone <- dir
				closeDst()
				return
			}
		}
	}
	wg.Add(2)
	go pump("c2s", cbr, up, c2sP, &ws.ClientEnd, func() { closeWrite(up) })
	go pump("s2c", ubr, client, s2cP, &ws.ServerEnd, func() { client.Close() })
	first := <-firstDone
	if first == "c2s" {
		c.end(conn, "client")
	} else {
		c.end(conn, "proxy")
	}
	wg.Wait()
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = c.Close()
}

// replayConn reads from r (bytes already consumed from the socket, then the
// socket) and writes to the connection.
type replayConn struct {
	net.Conn
	r io.Reader
}

func (c *replayConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// recordTracker follows the TLS record boundaries of the client's byte
// stream, to tell how the client ended (close_notify or not).
type recordTracker struct {
	r       io.Reader
	hdr     []byte
	left    int
	records [][2]int // type, length
}

func (t *recordTracker) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	b := p[:n]
	for len(b) > 0 {
		if t.left > 0 {
			k := min(t.left, len(b))
			t.left -= k
			b = b[k:]
			continue
		}
		need := 5 - len(t.hdr)
		k := min(need, len(b))
		t.hdr = append(t.hdr, b[:k]...)
		b = b[k:]
		if len(t.hdr) == 5 {
			l := int(binary.BigEndian.Uint16(t.hdr[3:5]))
			t.records = append(t.records, [2]int{int(t.hdr[0]), l})
			if len(t.records) > 8 {
				t.records = t.records[1:]
			}
			t.left, t.hdr = l, t.hdr[:0]
		}
	}
	return n, err
}

// tail describes the last records and whether the last one was a
// close_notify alert.
func (t *recordTracker) tail(version uint16) ([]string, string) {
	var out []string
	recs := t.records
	if len(recs) > 3 {
		recs = recs[len(recs)-3:]
	}
	names := map[int]string{20: "ccs", 21: "alert", 22: "handshake", 23: "appdata"}
	for _, r := range recs {
		out = append(out, fmt.Sprintf("%s/%d", names[r[0]], r[1]))
	}
	if len(t.records) == 0 {
		return out, "no"
	}
	last := t.records[len(t.records)-1]
	switch {
	case last[0] == 21:
		return out, "yes"
	case version == tls.VersionTLS13 && last[0] == 23 && last[1] == 19:
		return out, "inferred"
	}
	return out, "no"
}
