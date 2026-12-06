package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// rawRequest is one HTTP/1.1 request as read off the wire: the head bytes
// exactly as sent and the body bytes as sent (still chunked if it was).
type rawRequest struct {
	head    []byte
	body    []byte // decoded from chunked transfer coding
	wire    []byte // head + body exactly as sent
	method  string
	target  string
	lines   [][2]string // header lines in order, names in wire case
	upgrade bool
}

func (r *rawRequest) header(name string) string {
	for _, l := range r.lines {
		if strings.EqualFold(l[0], name) {
			return l[1]
		}
	}
	return ""
}

const maxHead = 1 << 20

// readRawRequest reads one request: the head up to the blank line, then the
// body by Content-Length or chunked transfer coding.
func readRawRequest(br *bufio.Reader) (*rawRequest, error) {
	var head []byte
	for {
		line, err := br.ReadSlice('\n')
		head = append(head, line...)
		if err != nil {
			if err == bufio.ErrBufferFull {
				if len(head) > maxHead {
					return nil, errors.New("request head too large")
				}
				continue
			}
			if len(head) == 0 {
				return nil, err
			}
			return nil, io.ErrUnexpectedEOF
		}
		if bytes.Equal(line, []byte("\r\n")) || bytes.Equal(line, []byte("\n")) {
			if len(head) == len(line) { // tolerate blank lines between requests
				head = head[:0]
				continue
			}
			break
		}
		if len(head) > maxHead {
			return nil, errors.New("request head too large")
		}
	}
	r := &rawRequest{head: head}
	lines := strings.Split(strings.TrimRight(string(head), "\r\n"), "\n")
	parts := strings.SplitN(strings.TrimRight(lines[0], "\r"), " ", 3)
	if len(parts) != 3 {
		return nil, fmt.Errorf("bad request line %q", lines[0])
	}
	r.method, r.target = parts[0], parts[1]
	for _, l := range lines[1:] {
		l = strings.TrimRight(l, "\r")
		name, value, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		r.lines = append(r.lines, [2]string{name, strings.TrimSpace(value)})
	}
	r.upgrade = strings.EqualFold(r.header("Upgrade"), "websocket")
	r.wire = append([]byte(nil), head...)
	if strings.Contains(strings.ToLower(r.header("Transfer-Encoding")), "chunked") {
		for {
			sizeLine, err := br.ReadString('\n')
			if err != nil {
				return nil, err
			}
			r.wire = append(r.wire, sizeLine...)
			sz, _, _ := strings.Cut(strings.TrimSpace(sizeLine), ";")
			n, err := strconv.ParseInt(sz, 16, 64)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("bad chunk size %q", sizeLine)
			}
			if n == 0 {
				for { // trailers up to the blank line
					t, err := br.ReadString('\n')
					if err != nil {
						return nil, err
					}
					r.wire = append(r.wire, t...)
					if t == "\r\n" || t == "\n" {
						return r, nil
					}
				}
			}
			chunk := make([]byte, n+2)
			if _, err := io.ReadFull(br, chunk); err != nil {
				return nil, err
			}
			r.wire = append(r.wire, chunk...)
			r.body = append(r.body, chunk[:n]...)
		}
	}
	if cl := r.header("Content-Length"); cl != "" {
		n, err := strconv.ParseInt(cl, 10, 64)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("bad Content-Length %q", cl)
		}
		r.body = make([]byte, n)
		if _, err := io.ReadFull(br, r.body); err != nil {
			return nil, err
		}
		r.wire = append(r.wire, r.body...)
	}
	return r, nil
}

// exchangeOf records the request features of r.
func exchangeOf(seq int, r *rawRequest) *Exchange {
	ex := &Exchange{Seq: seq, Method: r.method, HeadBytes: len(r.head), BodyLen: len(r.body)}
	u, err := url.Parse(r.target)
	path := r.target
	if err == nil {
		path = u.Path
		for k := range u.Query() {
			ex.QueryKeys = append(ex.QueryKeys, k)
		}
		sort.Strings(ex.QueryKeys)
	}
	ex.Path = path
	ex.RequestLine = r.method + " " + path
	if len(ex.QueryKeys) > 0 {
		ex.RequestLine += "?" + strings.Join(ex.QueryKeys, "&")
	}
	first, _, _ := strings.Cut(string(r.head), "\r\n")
	if i := strings.LastIndexByte(first, ' '); i >= 0 {
		ex.RequestLine += first[i:]
	}
	for _, l := range r.lines {
		ex.Headers = append(ex.Headers, headerOf(l[0], l[1]))
	}
	ex.ContentEncoding = strings.ToLower(r.header("Content-Encoding"))
	ex.TransferEncoding = strings.ToLower(r.header("Transfer-Encoding"))
	body := r.body
	switch ex.ContentEncoding {
	case "zstd":
		ex.Zstd = zstdInfo(body)
		if d, err := zstdDecode(body); err == nil {
			body = d
		}
	case "gzip":
		if zr, err := gzip.NewReader(bytes.NewReader(body)); err == nil {
			if d, err := io.ReadAll(zr); err == nil {
				body = d
			}
		}
	}
	if ex.ContentEncoding != "" {
		ex.DecodedLen = len(body)
	}
	ex.Body = bodyFeatures(body)
	return ex
}

func zstdDecode(b []byte) ([]byte, error) {
	d, err := zstd.NewReader(nil, zstd.WithDecoderMaxMemory(256<<20))
	if err != nil {
		return nil, err
	}
	defer d.Close()
	return d.DecodeAll(b, nil)
}

// ZstdInfo is the frame layout of a zstd body: what tells one encoder (and
// level) from another without the content.
type ZstdInfo struct {
	Frames        int    `json:"frames"`
	SingleSegment bool   `json:"single_segment"`
	Checksum      bool   `json:"checksum"`
	DictIDBytes   int    `json:"dict_id_bytes"`
	FCSBytes      int    `json:"fcs_bytes"`
	WindowLog     int    `json:"window_log,omitempty"`
	Blocks        string `json:"blocks"`
	Error         string `json:"error,omitempty"`
}

// zstdInfo walks the frame headers and block headers of b (RFC 8878 §3.1).
func zstdInfo(b []byte) *ZstdInfo {
	zi := &ZstdInfo{}
	counts := map[string]int{}
	for len(b) > 0 {
		if len(b) < 6 || binary.LittleEndian.Uint32(b) != 0xFD2FB528 {
			zi.Error = "not a zstd frame"
			break
		}
		zi.Frames++
		fhd := b[4]
		b = b[5:]
		fcsFlag, single, checksum, dictFlag := fhd>>6, fhd&0x20 != 0, fhd&0x04 != 0, fhd&0x03
		if zi.Frames == 1 {
			zi.SingleSegment, zi.Checksum = single, checksum
			zi.DictIDBytes = []int{0, 1, 2, 4}[dictFlag]
			zi.FCSBytes = []int{0, 2, 4, 8}[fcsFlag]
			if fcsFlag == 0 && single {
				zi.FCSBytes = 1
			}
		}
		if !single {
			if len(b) < 1 {
				zi.Error = "truncated"
				break
			}
			if zi.Frames == 1 {
				zi.WindowLog = 10 + int(b[0]>>3)
			}
			b = b[1:]
		}
		skip := zi.DictIDBytes + zi.FCSBytes
		if len(b) < skip {
			zi.Error = "truncated"
			break
		}
		b = b[skip:]
		for {
			if len(b) < 3 {
				zi.Error = "truncated block"
				return finishZstd(zi, counts)
			}
			h := uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16
			last, typ, size := h&1 == 1, (h>>1)&3, int(h>>3)
			b = b[3:]
			n := size
			if typ == 1 {
				n = 1
			}
			counts[[]string{"raw", "rle", "compressed", "reserved"}[typ]]++
			if len(b) < n {
				zi.Error = "truncated block"
				return finishZstd(zi, counts)
			}
			b = b[n:]
			if last {
				break
			}
		}
		if checksum {
			if len(b) < 4 {
				zi.Error = "truncated checksum"
				break
			}
			b = b[4:]
		}
	}
	return finishZstd(zi, counts)
}

func finishZstd(zi *ZstdInfo, counts map[string]int) *ZstdInfo {
	var parts []string
	for _, k := range []string{"compressed", "raw", "rle", "reserved"} {
		if counts[k] > 0 {
			parts = append(parts, fmt.Sprintf("%s=%d", k, counts[k]))
		}
	}
	zi.Blocks = strings.Join(parts, ",")
	return zi
}
