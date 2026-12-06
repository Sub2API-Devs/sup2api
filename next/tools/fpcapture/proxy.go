package main

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
)

// proxyConnect reads an HTTP CONNECT request, records it and answers 200;
// the tunnel then carries the client's TLS.
func proxyConnect(br *bufio.Reader, w io.Writer) (*ProxyHS, error) {
	req, err := readRawRequest(br)
	if err != nil {
		return nil, err
	}
	hs := &ProxyHS{Kind: "connect", Target: req.target}
	first, _, _ := strings.Cut(string(req.head), "\r\n")
	hs.Lines = append(hs.Lines, first)
	for _, l := range req.lines {
		v := l[1]
		if strings.EqualFold(l[0], "proxy-authorization") {
			scheme, _, _ := strings.Cut(v, " ")
			v = scheme + " <redacted>"
		}
		hs.Lines = append(hs.Lines, l[0]+": "+v)
	}
	if req.method != "CONNECT" {
		_, _ = io.WriteString(w, "HTTP/1.1 405 Method Not Allowed\r\nContent-Length: 0\r\n\r\n")
		return hs, fmt.Errorf("proxy got %s, not CONNECT", req.method)
	}
	_, err = io.WriteString(w, "HTTP/1.1 200 Connection established\r\n\r\n")
	return hs, err
}

// socksAuth is the username/password the SOCKS5 listener asks for; empty
// means no authentication.
type socksAuth struct{ user, pass string }

// handshake runs the server side of a SOCKS5 CONNECT (RFC 1928, RFC 1929).
func (a socksAuth) handshake(br *bufio.Reader, w io.Writer) (*ProxyHS, error) {
	hs := &ProxyHS{Kind: "socks5"}
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(br, hdr); err != nil {
		return hs, err
	}
	if hdr[0] != 5 {
		return hs, fmt.Errorf("SOCKS version %d", hdr[0])
	}
	methods := make([]byte, hdr[1])
	if _, err := io.ReadFull(br, methods); err != nil {
		return hs, err
	}
	offered := map[byte]bool{}
	for _, m := range methods {
		hs.Methods = append(hs.Methods, int(m))
		offered[m] = true
	}
	choice := byte(0xff)
	switch {
	case a.user != "" && offered[2]:
		choice = 2
	case a.user == "" && offered[0]:
		choice = 0
	}
	c := int(choice)
	hs.Method = &c
	if _, err := w.Write([]byte{5, choice}); err != nil {
		return hs, err
	}
	if choice == 0xff {
		return hs, errors.New("no acceptable SOCKS method")
	}
	if choice == 2 {
		v := make([]byte, 2)
		if _, err := io.ReadFull(br, v); err != nil {
			return hs, err
		}
		user := make([]byte, v[1])
		if _, err := io.ReadFull(br, user); err != nil {
			return hs, err
		}
		pl, err := br.ReadByte()
		if err != nil {
			return hs, err
		}
		pass := make([]byte, pl)
		if _, err := io.ReadFull(br, pass); err != nil {
			return hs, err
		}
		ok := string(user) == a.user && string(pass) == a.pass
		status := byte(0)
		if !ok {
			status = 1
		}
		if _, err := w.Write([]byte{1, status}); err != nil || !ok {
			return hs, errors.New("SOCKS authentication failed")
		}
	}
	req := make([]byte, 4)
	if _, err := io.ReadFull(br, req); err != nil {
		return hs, err
	}
	hs.Command, hs.ATYP = int(req[1]), int(req[3])
	var host string
	switch req[3] {
	case 1:
		b := make([]byte, 4)
		if _, err := io.ReadFull(br, b); err != nil {
			return hs, err
		}
		host = net.IP(b).String()
	case 3:
		l, err := br.ReadByte()
		if err != nil {
			return hs, err
		}
		b := make([]byte, l)
		if _, err := io.ReadFull(br, b); err != nil {
			return hs, err
		}
		host = string(b)
	case 4:
		b := make([]byte, 16)
		if _, err := io.ReadFull(br, b); err != nil {
			return hs, err
		}
		host = net.IP(b).String()
	default:
		return hs, fmt.Errorf("SOCKS address type %d", req[3])
	}
	pb := make([]byte, 2)
	if _, err := io.ReadFull(br, pb); err != nil {
		return hs, err
	}
	hs.Target = net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(pb))))
	if req[1] != 1 {
		_, _ = w.Write([]byte{5, 7, 0, 1, 0, 0, 0, 0, 0, 0})
		return hs, fmt.Errorf("SOCKS command %d", req[1])
	}
	_, err := w.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
	return hs, err
}
