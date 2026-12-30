package bridge

import (
	"bufio"
	"compress/flate"
	"compress/zlib"
	"io"

	"github.com/andybalholm/brotli"
)

// lazyDecoder opens its decoder at the first read. Opening may need the first bytes of the body, which a stream need
// not have sent yet when its headers arrive.
type lazyDecoder struct {
	src  io.Reader
	open func(io.Reader) (io.Reader, error)
	dec  io.Reader
}

func (d *lazyDecoder) Read(p []byte) (int, error) {
	if d.dec == nil {
		dec, err := d.open(d.src)
		if err != nil {
			return 0, err
		}
		d.dec = dec
	}
	return d.dec.Read(p)
}

func openBrotli(src io.Reader) (io.Reader, error) { return brotli.NewReader(src), nil }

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
