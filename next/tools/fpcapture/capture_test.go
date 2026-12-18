package main

import (
	"bufio"
	"bytes"
	"compress/flate"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

// fakeUpstream answers plain HTTP with "ok" and a WebSocket upgrade with a
// 101 offering permessage-deflate, a ping, then one text frame per client
// text message.
func fakeUpstream(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				br := bufio.NewReader(c)
				for {
					req, err := readRawRequest(br)
					if err != nil {
						return
					}
					if !req.upgrade {
						io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: 2\r\n\r\nok")
						continue
					}
					io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
						"Sec-WebSocket-Accept: x\r\nSec-WebSocket-Extensions: permessage-deflate\r\n\r\n")
					c.Write([]byte{0x89, 0x01, 'p'}) // ping
					for {
						f, err := readFrame(br)
						if err != nil {
							return
						}
						if f.opcode == 1 || (f.opcode == 0 && f.hdr.Fin) {
							if f.hdr.Fin {
								msg := []byte(`{"type":"response.completed"}`)
								c.Write(append([]byte{0x81, byte(len(msg))}, msg...))
							}
						}
					}
				}
			}(c)
		}
	}()
	return "http://" + ln.Addr().String()
}

func listen(t *testing.T, c *capturer, via string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go c.serve(ln, via)
	return ln.Addr().String()
}

// maskedFrame builds a client frame.
func maskedFrame(first byte, payload []byte) []byte {
	key := []byte{1, 2, 3, 4}
	var b []byte
	b = append(b, first)
	switch n := len(payload); {
	case n < 126:
		b = append(b, 0x80|byte(n))
	case n <= 0xffff:
		b = append(b, 0x80|126, byte(n>>8), byte(n))
	default:
		b = append(b, 0x80|127)
		b = binary.BigEndian.AppendUint64(b, uint64(n))
	}
	b = append(b, key...)
	for i, p := range payload {
		b = append(b, p^key[i%4])
	}
	return b
}

func deflateMsg(t *testing.T, msg []byte) []byte {
	var buf bytes.Buffer
	zw, _ := flate.NewWriter(&buf, flate.BestSpeed)
	zw.Write(msg)
	if err := zw.Flush(); err != nil {
		t.Fatal(err)
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte{0, 0, 0xff, 0xff})
}

func TestCaptureEndToEnd(t *testing.T) {
	dir := t.TempDir()
	issuer, err := newIssuer(filepath.Join(dir, "ca"))
	if err != nil {
		t.Fatal(err)
	}
	up, _ := url.Parse(fakeUpstream(t))
	out := filepath.Join(dir, "cap.json")
	c := newCapturer(out, issuer, up)
	c.socks = socksAuth{user: "u", pass: "p"}
	direct, connect, socks := listen(t, c, "direct"), listen(t, c, "connect"), listen(t, c, "socks5")
	pool := x509.NewCertPool()
	pool.AddCert(issuer.ca)

	dial := func(via string) *tls.Conn {
		t.Helper()
		var raw net.Conn
		switch via {
		case "direct":
			raw, err = net.Dial("tcp", direct)
		case "connect":
			raw, err = net.Dial("tcp", connect)
			if err == nil {
				io.WriteString(raw, "CONNECT chatgpt.com:443 HTTP/1.1\r\nHost: chatgpt.com:443\r\nProxy-Connection: Keep-Alive\r\nProxy-Authorization: Basic c2VjcmV0\r\n\r\n")
				resp, rerr := http.ReadResponse(bufio.NewReader(raw), nil)
				if rerr != nil || resp.StatusCode != 200 {
					t.Fatalf("CONNECT: %v %v", resp, rerr)
				}
			}
		case "socks5":
			raw, err = net.Dial("tcp", socks)
			if err == nil {
				raw.Write([]byte{5, 2, 0, 2})
				b := make([]byte, 2)
				io.ReadFull(raw, b)
				raw.Write([]byte{1, 1, 'u', 1, 'p'})
				io.ReadFull(raw, b)
				req := append([]byte{5, 1, 0, 3, byte(len("chatgpt.com"))}, "chatgpt.com"...)
				raw.Write(append(req, 1, 187))
				io.ReadFull(raw, make([]byte, 10))
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		tc := tls.Client(raw, &tls.Config{RootCAs: pool, ServerName: "chatgpt.com"})
		if err := tc.Handshake(); err != nil {
			t.Fatalf("%s handshake: %v", via, err)
		}
		return tc
	}

	// HTTP with a zstd body, over CONNECT.
	body := []byte(`{"model":"m","stream":true,"store":false,"input":[1,2],"client_metadata":{"x-codex-window-id":"w","session_id":"s"}}`)
	enc, _ := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault))
	zbody := enc.EncodeAll(body, nil)
	hc := dial("connect")
	fmt.Fprintf(hc, "POST /backend-api/codex/responses HTTP/1.1\r\nhost: chatgpt.com\r\nauthorization: Bearer secret-token\r\n"+
		"content-encoding: zstd\r\nsession-id: 0195f3a2-7b1c-7d4e-9a8b-1234567890ab\r\ncontent-length: %d\r\n\r\n", len(zbody))
	hc.Write(zbody)
	resp, err := http.ReadResponse(bufio.NewReader(hc), nil)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("POST: %v %v", resp, err)
	}
	io.ReadAll(resp.Body)
	hc.Close()

	// WebSocket over SOCKS5: a compressed message in two fragments, a pong.
	wc := dial("socks5")
	io.WriteString(wc, "GET /backend-api/codex/responses HTTP/1.1\r\nHost: chatgpt.com\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n"+
		"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nauthorization: Bearer t\r\n"+
		"sec-websocket-extensions: permessage-deflate; client_max_window_bits\r\n\r\n")
	wbr := bufio.NewReader(wc)
	resp, err = http.ReadResponse(wbr, nil)
	if err != nil || resp.StatusCode != 101 {
		t.Fatalf("upgrade: %v %v", resp, err)
	}
	if f, err := readFrame(wbr); err != nil || f.opcode != 9 {
		t.Fatalf("ping: %v %v", f, err)
	}
	wc.Write(maskedFrame(0x8a, []byte("p")))
	msg := []byte(`{"type":"response.create","model":"m","input":[],"client_metadata":{"b":"1","a":"2"}}`)
	comp := deflateMsg(t, msg)
	half := len(comp) / 2
	wc.Write(maskedFrame(0x41, comp[:half])) // text, RSV1, not FIN
	wc.Write(maskedFrame(0x80, comp[half:])) // continuation, FIN
	if f, err := readFrame(wbr); err != nil || f.opcode != 1 {
		t.Fatalf("answer: %v %v", f, err)
	}
	wc.Close()

	// A plain direct TLS connection that only says hello.
	dial("direct").Close()

	deadline := time.Now().Add(5 * time.Second)
	for {
		c.mu.Lock()
		done := len(c.capture.Connections) == 3
		for _, conn := range c.capture.Connections {
			done = done && conn.End != nil
		}
		c.mu.Unlock()
		if done || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	c.flush()
	capture, err := readCapture(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(capture.Connections) != 3 {
		t.Fatalf("connections = %d", len(capture.Connections))
	}
	raw, _ := os.ReadFile(out)
	for _, secret := range []string{"secret-token", "c2VjcmV0", "dGhlIHNhbXBsZSBub25jZQ", "0195f3a2"} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Errorf("capture file keeps %q", secret)
		}
	}
	byVia := map[string]*Conn{}
	for _, conn := range capture.Connections {
		byVia[conn.Via] = conn
	}

	h := byVia["connect"]
	if h.Proxy == nil || h.Proxy.Target != "chatgpt.com:443" || h.Proxy.Lines[3] != "Proxy-Authorization: Basic <redacted>" {
		t.Errorf("CONNECT record %+v", h.Proxy)
	}
	if h.TLS == nil || h.TLS.SNI != "chatgpt.com" || h.TLS.JA4 == "" || h.TLS.JA3Hash == "" {
		t.Errorf("TLS record %+v", h.TLS)
	}
	ex := h.Exchanges[0]
	if got := strings.Join(headerNames(ex.Headers), ","); got != "host,authorization,content-encoding,session-id,content-length" {
		t.Errorf("header order %s", got)
	}
	if ex.Headers[1].Shape != "bearer:b64-12" || ex.Headers[3].Shape != "uuid-v7" || ex.Headers[0].Value != "chatgpt.com" {
		t.Errorf("header values %+v", ex.Headers)
	}
	if ex.Zstd == nil || ex.Zstd.Error != "" || ex.DecodedLen != len(body) {
		t.Errorf("zstd %+v decoded %d", ex.Zstd, ex.DecodedLen)
	}
	if ex.Body == nil || strings.Join(ex.Body.Keys, ",") != "model,stream,store,input,client_metadata" ||
		strings.Join(ex.Body.ClientMetadataKeys, ",") != "session_id,x-codex-window-id" || ex.Body.InputItems != 2 {
		t.Errorf("body %+v", ex.Body)
	}
	if ex.Status != 200 || h.End.FirstCloser != "client" {
		t.Errorf("status %d end %+v", ex.Status, h.End)
	}

	w := byVia["socks5"]
	if w.Proxy == nil || w.Proxy.Target != "chatgpt.com:443" || w.Proxy.ATYP != 3 || fmt.Sprint(w.Proxy.Methods) != "[0 2]" || *w.Proxy.Method != 2 {
		t.Errorf("SOCKS record %+v", w.Proxy)
	}
	ws := w.Exchanges[0].WS
	if ws == nil || ws.OfferedExtensions != "permessage-deflate; client_max_window_bits" {
		t.Fatalf("ws %+v", ws)
	}
	if got := strings.Join(ws.Controls, ","); got != "s2c ping,c2s pong,c2s text,s2c text" {
		t.Errorf("controls %s", got)
	}
	var create *WSMessage
	for i := range ws.Messages {
		if ws.Messages[i].Dir == "c2s" && ws.Messages[i].Opcode == "text" {
			create = &ws.Messages[i]
		}
	}
	if create == nil || create.Frames != 2 || !create.Compressed || create.CompressedFrames != 1 || create.Len != len(msg) || create.Error != "" {
		t.Fatalf("message %+v", create)
	}
	if create.Body.Type != "response.create" || strings.Join(create.Body.ClientMetadataOrder, ",") != "b,a" ||
		strings.Join(create.Body.ClientMetadataKeys, ",") != "a,b" {
		t.Errorf("message body %+v", create.Body)
	}
	if len(create.DecodedFragmentLens) != 2 || create.DecodedFragmentLens[0]+create.DecodedFragmentLens[1] != len(msg) {
		t.Errorf("decoded fragments %v", create.DecodedFragmentLens)
	}
	for _, f := range ws.Frames {
		if f.Dir == "c2s" && !f.Masked || f.Dir == "s2c" && f.Masked {
			t.Errorf("mask %+v", f)
		}
	}
	if ws.ClientEnd != "eof" || w.End.FirstCloser != "client" {
		t.Errorf("client end %q %+v", ws.ClientEnd, w.End)
	}
	if w.End.CloseNotify == "" {
		t.Errorf("close_notify not judged: %+v", w.End)
	}

	if d := Compare(capture, capture, compareOpts{}); len(d) != 0 {
		t.Errorf("self compare: %+v", d)
	}
	other, _ := readCapture(out)
	for _, conn := range other.Connections {
		if conn.Via == "connect" {
			hs := conn.Exchanges[0].Headers
			hs[1], hs[2] = hs[2], hs[1]
			conn.TLS.CipherSuites = conn.TLS.CipherSuites[1:]
		}
	}
	diffs := Compare(capture, other, compareOpts{})
	paths := map[string]bool{}
	for _, d := range diffs {
		paths[d.Path[strings.Index(d.Path, "]")+1:]] = true
	}
	for _, want := range []string{".exchange[1].header_order", ".tls.cipher_suites"} {
		if !paths[want] {
			t.Errorf("compare missed %s: %+v", want, diffs)
		}
	}
	if d := Compare(capture, other, compareOpts{ignore: []string{"header_order", ".tls."}}); len(d) != 0 {
		t.Errorf("ignore kept %+v", d)
	}
}

func TestShapeOf(t *testing.T) {
	for v, want := range map[string]string{
		"0195f3a2-7b1c-7d4e-9a8b-1234567890ab": "uuid-v7",
		"Bearer eyJhbGciOi.eyJzdWIi.sig":       "bearer:jwt",
		"1765000000000":                        "int",
		"dGhlIHNhbXBsZSBub25jZQ==":             "b64-24",
		"":                                     "empty",
	} {
		if got := shapeOf(v); got != want {
			t.Errorf("shapeOf(%q) = %s, want %s", v, got, want)
		}
	}
	h := headerOf("Cookie", "__cf_bm=abc; _cfuvid=def")
	if h.Value != "" || h.Shape != "names=__cf_bm;_cfuvid" {
		t.Errorf("cookie %+v", h)
	}
}

func TestZstdInfo(t *testing.T) {
	enc, _ := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderCRC(true))
	zi := zstdInfo(enc.EncodeAll(bytes.Repeat([]byte(`{"a":1}`), 1000), nil))
	if zi.Error != "" || zi.Frames != 1 || !zi.Checksum || zi.Blocks == "" {
		t.Errorf("%+v", zi)
	}
	b, _ := json.Marshal(zi)
	if !strings.Contains(string(b), `"checksum":true`) {
		t.Errorf("%s", b)
	}
}

// -socks-http-proxy: a golden CONNECT against a candidate SOCKS5 on the SOCKS
// listener compares only the target; anything else still differs.
func TestCompareSocksHTTPProxy(t *testing.T) {
	conn := func(kind, target string) *Conn {
		return &Conn{Via: "socks5", Proxy: &ProxyHS{Kind: kind, Target: target},
			Exchanges: []*Exchange{{Method: "GET", Path: "/backend-api/wham/accounts/check"}}}
	}
	g := &Capture{Connections: []*Conn{conn("connect", "chatgpt.com:443")}}
	c := &Capture{Connections: []*Conn{conn("socks5", "chatgpt.com:443")}}
	if n := len(Compare(g, c, compareOpts{})); n == 0 {
		t.Fatal("without the option the handshakes differ")
	}
	if d := Compare(g, c, compareOpts{socksHTTPProxy: true}); len(d) != 0 {
		t.Fatalf("with the option: %v", d)
	}
	c.Connections[0].Proxy.Target = "example.com:443"
	if d := Compare(g, c, compareOpts{socksHTTPProxy: true}); len(d) != 1 {
		t.Fatalf("a different target must differ: %v", d)
	}
}

func TestCompareCookieNamesAsSet(t *testing.T) {
	capOf := func(shape string) *Capture {
		return &Capture{Connections: []*Conn{{Via: "direct", Exchanges: []*Exchange{{Method: "POST", Path: "/backend-api/codex/responses",
			Headers: []Header{{Name: "cookie", Shape: shape}}}}}}}
	}
	if d := Compare(capOf("names=__oailb;__cf_bm"), capOf("names=__cf_bm;__oailb"), compareOpts{}); len(d) != 0 {
		t.Fatalf("cookie order must not count: %v", d)
	}
	if d := Compare(capOf("names=__oailb;__cf_bm"), capOf("names=__cf_bm"), compareOpts{}); len(d) != 1 {
		t.Fatalf("a missing cookie must differ: %v", d)
	}
}
