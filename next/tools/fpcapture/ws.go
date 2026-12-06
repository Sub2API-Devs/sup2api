package main

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"errors"
	"io"
	"strings"
)

// WSSession is a WebSocket session after the upgrade: every frame header in
// both directions, the messages they form, and the control-frame sequence.
type WSSession struct {
	OfferedExtensions  string `json:"offered_extensions,omitempty"`
	AcceptedExtensions string `json:"accepted_extensions,omitempty"`
	// Frames are all frame headers in arrival order (both directions).
	Frames   []WSFrame   `json:"frames"`
	Messages []WSMessage `json:"messages"`
	// Controls is the order of control frames and data messages, e.g.
	// "s2c ping", "c2s pong", "c2s text".
	Controls []string `json:"controls"`
	// ClientEnd/ServerEnd say how each side's stream ended: "close-frame
	// then eof", "eof", "error: ...".
	ClientEnd string `json:"client_end,omitempty"`
	ServerEnd string `json:"server_end,omitempty"`
}

// WSFrame is one frame header. LenForm is the payload length encoding used
// (7, 16 or 64 bits); a minimal encoder always uses the shortest.
type WSFrame struct {
	Dir     string  `json:"dir"`
	Fin     bool    `json:"fin"`
	RSV1    bool    `json:"rsv1,omitempty"`
	RSV2    bool    `json:"rsv2,omitempty"`
	RSV3    bool    `json:"rsv3,omitempty"`
	Opcode  string  `json:"opcode"`
	Masked  bool    `json:"masked"`
	LenForm int     `json:"len_form"`
	Len     int     `json:"len"`
	AtMS    float64 `json:"at_ms"`
}

// WSMessage is one complete message (or control frame).
type WSMessage struct {
	Dir    string `json:"dir"`
	Opcode string `json:"opcode"`
	Frames int    `json:"frames"`
	// FragmentLens are the wire payload lengths of the frames;
	// DecodedFragmentLens the decompressed length of each when compressed.
	FragmentLens        []int `json:"fragment_lens,omitempty"`
	DecodedFragmentLens []int `json:"decoded_fragment_lens,omitempty"`
	Compressed          bool  `json:"compressed,omitempty"`
	// CompressedFrames counts the frames with RSV1 set (only the first may
	// carry it per RFC 7692; a client compressing each fragment sets it on
	// every one).
	CompressedFrames int           `json:"compressed_frames,omitempty"`
	Len              int           `json:"len"`
	Body             *BodyFeatures `json:"body,omitempty"`
	CloseCode        int           `json:"close_code,omitempty"`
	Error            string        `json:"error,omitempty"`
}

var opcodeNames = map[byte]string{0: "cont", 1: "text", 2: "binary", 8: "close", 9: "ping", 10: "pong"}

func opName(op byte) string {
	if n, ok := opcodeNames[op]; ok {
		return n
	}
	return "op" + string(rune('0'+op))
}

// wsFrame is one frame read off the wire.
type wsFrame struct {
	hdr     WSFrame
	opcode  byte
	payload []byte // unmasked
	wire    []byte
}

// readFrame reads one WebSocket frame.
func readFrame(r io.Reader) (*wsFrame, error) {
	h := make([]byte, 2)
	if _, err := io.ReadFull(r, h); err != nil {
		return nil, err
	}
	wire := append([]byte(nil), h...)
	f := &wsFrame{opcode: h[0] & 0x0f}
	f.hdr = WSFrame{Fin: h[0]&0x80 != 0, RSV1: h[0]&0x40 != 0, RSV2: h[0]&0x20 != 0, RSV3: h[0]&0x10 != 0,
		Opcode: opName(f.opcode), Masked: h[1]&0x80 != 0, LenForm: 7}
	n := uint64(h[1] & 0x7f)
	switch n {
	case 126:
		b := make([]byte, 2)
		if _, err := io.ReadFull(r, b); err != nil {
			return nil, err
		}
		wire = append(wire, b...)
		n, f.hdr.LenForm = uint64(binary.BigEndian.Uint16(b)), 16
	case 127:
		b := make([]byte, 8)
		if _, err := io.ReadFull(r, b); err != nil {
			return nil, err
		}
		wire = append(wire, b...)
		n, f.hdr.LenForm = binary.BigEndian.Uint64(b), 64
	}
	if n > 1<<30 {
		return nil, errors.New("frame too large")
	}
	var key []byte
	if f.hdr.Masked {
		key = make([]byte, 4)
		if _, err := io.ReadFull(r, key); err != nil {
			return nil, err
		}
		wire = append(wire, key...)
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(r, p); err != nil {
		return nil, err
	}
	wire = append(wire, p...)
	if key != nil {
		for i := range p {
			p[i] ^= key[i%4]
		}
	}
	f.hdr.Len = int(n)
	f.payload, f.wire = p, wire
	return f, nil
}

// deflateParams are the negotiated permessage-deflate parameters of one
// direction.
type deflateParams struct {
	enabled   bool
	takeover  bool // context takeover (no *_no_context_takeover)
	maxWindow int
}

// parseDeflate reads the accepted Sec-WebSocket-Extensions of the 101 and
// returns the parameters of the client→server and server→client streams.
func parseDeflate(accepted string) (c2s, s2c deflateParams) {
	for _, ext := range strings.Split(accepted, ",") {
		params := strings.Split(ext, ";")
		if strings.TrimSpace(params[0]) != "permessage-deflate" {
			continue
		}
		c2s = deflateParams{enabled: true, takeover: true, maxWindow: 15}
		s2c = c2s
		for _, p := range params[1:] {
			k, _, _ := strings.Cut(strings.TrimSpace(p), "=")
			switch k {
			case "client_no_context_takeover":
				c2s.takeover = false
			case "server_no_context_takeover":
				s2c.takeover = false
			}
		}
		return
	}
	return
}

// inflater decompresses the messages of one direction, keeping the
// sliding window between messages when context takeover is on.
type inflater struct {
	params deflateParams
	dict   []byte
}

var deflateTail = []byte{0x00, 0x00, 0xff, 0xff, 0x01, 0x00, 0x00, 0xff, 0xff}

func (in *inflater) inflate(compressed []byte) ([]byte, error) {
	src := io.MultiReader(bytes.NewReader(compressed), bytes.NewReader(deflateTail))
	var zr io.ReadCloser
	if in.params.takeover {
		zr = flate.NewReaderDict(src, in.dict)
	} else {
		zr = flate.NewReader(src)
	}
	out, err := io.ReadAll(zr)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return out, err
	}
	if in.params.takeover {
		in.dict = append(in.dict, out...)
		if len(in.dict) > 32768 {
			in.dict = append([]byte(nil), in.dict[len(in.dict)-32768:]...)
		}
	}
	return out, nil
}

// assembler turns the frames of one direction into messages.
type assembler struct {
	dir     string
	inflate *inflater
	cur     *WSMessage
	payload []byte
	// perFrame holds each compressed fragment so its decoded size can be
	// told (a client compressing per fragment ends each with a sync flush).
	perFrame [][]byte
}

// add consumes a frame and returns a finished message, if any.
func (a *assembler) add(f *wsFrame) *WSMessage {
	if f.opcode >= 8 { // control frames stand alone
		m := &WSMessage{Dir: a.dir, Opcode: f.hdr.Opcode, Frames: 1, Len: len(f.payload)}
		if f.opcode == 8 && len(f.payload) >= 2 {
			m.CloseCode = int(binary.BigEndian.Uint16(f.payload))
		}
		return m
	}
	if a.cur == nil {
		a.cur = &WSMessage{Dir: a.dir, Opcode: f.hdr.Opcode, Compressed: f.hdr.RSV1}
		a.payload, a.perFrame = nil, nil
	}
	a.cur.Frames++
	a.cur.FragmentLens = append(a.cur.FragmentLens, len(f.payload))
	if f.hdr.RSV1 {
		a.cur.CompressedFrames++
	}
	a.payload = append(a.payload, f.payload...)
	a.perFrame = append(a.perFrame, f.payload)
	if !f.hdr.Fin {
		return nil
	}
	m := a.cur
	a.cur = nil
	data := a.payload
	if m.Compressed && a.inflate != nil && a.inflate.params.enabled {
		data = a.decode(m)
	}
	m.Len = len(data)
	if m.Opcode == "text" {
		m.Body = bodyFeatures(data)
	}
	return m
}

// decode inflates a compressed message. A sender that compresses each
// fragment on its own (RSV1 on every frame, each ending in a stripped sync
// flush) is decoded fragment by fragment; a standard one (RSV1 on the first
// frame only) as one stream, with the per-fragment sizes probed on a copy
// of the window.
func (a *assembler) decode(m *WSMessage) []byte {
	if m.CompressedFrames > 1 {
		var out []byte
		for _, frag := range a.perFrame {
			d, err := a.inflate.inflate(frag)
			if err != nil {
				m.Error = "inflate: " + err.Error()
			}
			m.DecodedFragmentLens = append(m.DecodedFragmentLens, len(d))
			out = append(out, d...)
		}
		return out
	}
	if len(a.perFrame) > 1 {
		probe := &inflater{params: a.inflate.params, dict: append([]byte(nil), a.inflate.dict...)}
		var acc []byte
		prev := 0
		for _, frag := range a.perFrame[:len(a.perFrame)-1] {
			acc = append(acc, frag...)
			zr := flate.NewReaderDict(bytes.NewReader(acc), probe.dict)
			d, _ := io.ReadAll(zr)
			m.DecodedFragmentLens = append(m.DecodedFragmentLens, len(d)-prev)
			prev = len(d)
		}
	}
	d, err := a.inflate.inflate(a.payload)
	if err != nil {
		m.Error = "inflate: " + err.Error()
	}
	if m.DecodedFragmentLens != nil {
		sum := 0
		for _, n := range m.DecodedFragmentLens {
			sum += n
		}
		m.DecodedFragmentLens = append(m.DecodedFragmentLens, len(d)-sum)
	}
	return d
}
