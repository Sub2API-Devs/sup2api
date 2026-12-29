package engine

import (
	"bufio"
	"compress/flate"
	"compress/zlib"
	"io"
	"net/http"
	"strings"

	"github.com/andybalholm/brotli"
)

// decodeBody undoes the encodings the bridge client leaves alone. The official client accepts gzip, br and deflate.
func decodeBody(resp *http.Response) {
	var open func(io.Reader) (io.Reader, error)
	switch strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding"))) {
	case "br":
		open = func(r io.Reader) (io.Reader, error) { return brotli.NewReader(r), nil }
	case "deflate":
		open = openDeflate
	default:
		return
	}
	resp.Header.Del("Content-Encoding")
	resp.Header.Del("Content-Length")
	resp.ContentLength = -1
	resp.Body = &decodedBody{src: resp.Body, open: open}
}

// decodedBody opens the decoder at the first read: before that a stream may not have sent anything yet.
type decodedBody struct {
	src  io.ReadCloser
	open func(io.Reader) (io.Reader, error)
	dec  io.Reader
}

func (b *decodedBody) Read(p []byte) (int, error) {
	if b.dec == nil {
		dec, err := b.open(b.src)
		if err != nil {
			return 0, err
		}
		b.dec = dec
	}
	return b.dec.Read(p)
}

func (b *decodedBody) Close() error { return b.src.Close() }

// openDeflate accepts the encoding with and without a zlib header, as servers send both.
func openDeflate(src io.Reader) (io.Reader, error) {
	r := bufio.NewReader(src)
	head, err := r.Peek(2)
	if len(head) == 0 {
		return nil, err
	}
	if len(head) == 2 && head[0]&0x0f == 8 && (uint(head[0])<<8|uint(head[1]))%31 == 0 {
		return zlib.NewReader(r)
	}
	return flate.NewReader(r), nil
}
