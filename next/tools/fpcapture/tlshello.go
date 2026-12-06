package main

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
)

// ClientHello is the structured fingerprint of a TLS ClientHello. GREASE
// values (RFC 8701) keep their position but are written as "grease", so two
// hellos of the same client compare equal although GREASE is random.
// Nothing secret or random is kept: no random, session id, key share bytes,
// PSK identities or binders.
type ClientHello struct {
	// RecordVersion is the version of the first record carrying the hello,
	// HelloVersion the legacy_version inside it.
	RecordVersion string `json:"record_version"`
	HelloVersion  string `json:"hello_version"`
	// Records is how many TLS records the hello spanned; FirstRecordLen the
	// length of the first one.
	Records        int `json:"records"`
	FirstRecordLen int `json:"first_record_len"`
	HandshakeLen   int `json:"handshake_len"`
	SessionIDLen   int `json:"session_id_len"`

	CipherSuites []string `json:"cipher_suites"`
	Compression  []int    `json:"compression_methods"`
	Extensions   []TLSExt `json:"extensions"`

	SNI               string     `json:"sni,omitempty"`
	ALPN              []string   `json:"alpn,omitempty"`
	SupportedGroups   []string   `json:"supported_groups,omitempty"`
	KeyShares         []KeyShare `json:"key_shares,omitempty"`
	SignatureAlgs     []string   `json:"signature_algorithms,omitempty"`
	SignatureAlgsCert []string   `json:"signature_algorithms_cert,omitempty"`
	SupportedVersions []string   `json:"supported_versions,omitempty"`
	PSKModes          []int      `json:"psk_key_exchange_modes,omitempty"`
	ECPointFormats    []int      `json:"ec_point_formats,omitempty"`
	CertCompression   []int      `json:"compress_certificate,omitempty"`
	RecordSizeLimit   int        `json:"record_size_limit,omitempty"`
	PaddingLen        int        `json:"padding_len,omitempty"`
	HasPSK            bool       `json:"pre_shared_key,omitempty"`
	HasEarlyData      bool       `json:"early_data,omitempty"`
	HasSessionTicket  bool       `json:"session_ticket,omitempty"`

	JA3     string `json:"ja3"`
	JA3Hash string `json:"ja3_hash"`
	JA4     string `json:"ja4"`
	JA4R    string `json:"ja4_r"`
	JA4O    string `json:"ja4_o"`
	JA4RO   string `json:"ja4_ro"`
}

// TLSExt is one extension in wire order. Data is the hex of the extension
// body for extensions whose body is stable for a client; it is left out for
// those carrying names, keys, tickets, padding or PSKs.
type TLSExt struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Len  int    `json:"len"`
	Data string `json:"data,omitempty"`
}

// KeyShare is one key_share entry: the group and the key length only.
type KeyShare struct {
	Group  string `json:"group"`
	KeyLen int    `json:"key_len"`
}

const greaseName = "grease"

func isGREASE(v uint16) bool { return v&0x0f0f == 0x0a0a && v>>8 == v&0xff }

func hex4(v uint16) string { return fmt.Sprintf("%04x", v) }

// u16name renders a 16-bit code point: "grease" or 4 lower-case hex digits.
func u16name(v uint16) string {
	if isGREASE(v) {
		return greaseName
	}
	return hex4(v)
}

var extNames = map[uint16]string{
	0: "server_name", 1: "max_fragment_length", 5: "status_request", 10: "supported_groups",
	11: "ec_point_formats", 13: "signature_algorithms", 14: "use_srtp", 15: "heartbeat",
	16: "alpn", 17: "status_request_v2", 18: "signed_certificate_timestamp", 21: "padding",
	22: "encrypt_then_mac", 23: "extended_master_secret", 27: "compress_certificate",
	28: "record_size_limit", 34: "delegated_credentials", 35: "session_ticket",
	41: "pre_shared_key", 42: "early_data", 43: "supported_versions", 44: "cookie",
	45: "psk_key_exchange_modes", 47: "certificate_authorities", 49: "post_handshake_auth",
	50: "signature_algorithms_cert", 51: "key_share", 57: "quic_transport_parameters",
	0x4469: "application_settings_old", 0x44cd: "application_settings",
	0xfe0d: "encrypted_client_hello", 0xff01: "renegotiation_info",
}

// volatileExt are extensions whose body changes per connection or per host.
var volatileExt = map[uint16]bool{0: true, 21: true, 35: true, 41: true, 44: true, 51: true, 0xfe0d: true}

// ReadClientHello reads TLS records from r until the ClientHello handshake
// message is complete. It returns the raw bytes read (to be replayed to the
// TLS server) and the parsed hello.
func ReadClientHello(r io.Reader) ([]byte, *ClientHello, error) {
	var raw, msg []byte
	records, firstLen := 0, 0
	var recVersion uint16
	for {
		hdr := make([]byte, 5)
		if _, err := io.ReadFull(r, hdr); err != nil {
			return raw, nil, err
		}
		raw = append(raw, hdr...)
		if hdr[0] != 0x16 {
			return raw, nil, fmt.Errorf("not a TLS handshake record (type %d)", hdr[0])
		}
		n := int(binary.BigEndian.Uint16(hdr[3:5]))
		body := make([]byte, n)
		if _, err := io.ReadFull(r, body); err != nil {
			return raw, nil, err
		}
		raw = append(raw, body...)
		if records == 0 {
			recVersion, firstLen = binary.BigEndian.Uint16(hdr[1:3]), n
		}
		records++
		msg = append(msg, body...)
		if len(msg) >= 4 {
			want := 4 + (int(msg[1])<<16 | int(msg[2])<<8 | int(msg[3]))
			if len(msg) >= want {
				ch, err := ParseClientHello(msg[:want])
				if err != nil {
					return raw, nil, err
				}
				ch.RecordVersion, ch.Records, ch.FirstRecordLen = hex4(recVersion), records, firstLen
				return raw, ch, nil
			}
		}
		if records > 64 {
			return raw, nil, errors.New("ClientHello spans too many records")
		}
	}
}

// ParseRecords parses a ClientHello given as TLS record bytes (what a
// capture of the wire holds).
func ParseRecords(b []byte) (*ClientHello, error) {
	_, ch, err := ReadClientHello(strings.NewReader(string(b)))
	return ch, err
}

// reader is a bounds-checked big-endian cursor.
type reader struct {
	b   []byte
	err error
}

func (r *reader) take(n int) []byte {
	if r.err != nil || n < 0 || n > len(r.b) {
		r.err = errors.New("truncated ClientHello")
		return nil
	}
	out := r.b[:n]
	r.b = r.b[n:]
	return out
}
func (r *reader) u8() int {
	b := r.take(1)
	if b == nil {
		return 0
	}
	return int(b[0])
}
func (r *reader) u16() uint16 {
	b := r.take(2)
	if b == nil {
		return 0
	}
	return binary.BigEndian.Uint16(b)
}
func (r *reader) vec8() *reader  { return &reader{b: r.take(r.u8())} }
func (r *reader) vec16() *reader { return &reader{b: r.take(int(r.u16()))} }

func u16list(r *reader) []uint16 {
	var out []uint16
	for len(r.b) >= 2 {
		out = append(out, r.u16())
	}
	return out
}

func names(vs []uint16) []string {
	out := make([]string, len(vs))
	for i, v := range vs {
		out[i] = u16name(v)
	}
	return out
}

// ParseClientHello parses a handshake message (type 1 with its 4-byte
// header) into a fingerprint.
func ParseClientHello(msg []byte) (*ClientHello, error) {
	if len(msg) < 4 || msg[0] != 1 {
		return nil, errors.New("not a ClientHello handshake message")
	}
	r := &reader{b: msg[4:]}
	ch := &ClientHello{HandshakeLen: len(msg) - 4}
	ch.HelloVersion = hex4(r.u16())
	r.take(32) // random
	ch.SessionIDLen = len(r.vec8().b)
	ciphers := u16list(r.vec16())
	for _, c := range r.vec8().b {
		ch.Compression = append(ch.Compression, int(c))
	}
	ch.CipherSuites = names(ciphers)
	var extIDs, groups, formats, sigs, versions []uint16
	exts := r.vec16()
	if r.err != nil {
		return nil, r.err
	}
	for len(exts.b) > 0 && exts.err == nil {
		id := exts.u16()
		body := exts.take(int(exts.u16()))
		if exts.err != nil {
			return nil, exts.err
		}
		extIDs = append(extIDs, id)
		e := TLSExt{ID: u16name(id), Name: extNames[id], Len: len(body)}
		if isGREASE(id) {
			e.Name, e.Len = greaseName, 0
		} else if !volatileExt[id] {
			e.Data = hex.EncodeToString(body)
		}
		ch.Extensions = append(ch.Extensions, e)
		br := &reader{b: body}
		switch id {
		case 0:
			list := br.vec16()
			for len(list.b) > 0 && list.err == nil {
				typ := list.u8()
				name := list.vec16()
				if typ == 0 && ch.SNI == "" {
					ch.SNI = string(name.b)
				}
			}
		case 10:
			groups = u16list(br.vec16())
			ch.SupportedGroups = names(groups)
		case 11:
			for _, f := range br.vec8().b {
				formats = append(formats, uint16(f))
				ch.ECPointFormats = append(ch.ECPointFormats, int(f))
			}
		case 13:
			sigs = u16list(br.vec16())
			ch.SignatureAlgs = names(sigs)
		case 50:
			ch.SignatureAlgsCert = names(u16list(br.vec16()))
		case 16:
			list := br.vec16()
			for len(list.b) > 0 && list.err == nil {
				ch.ALPN = append(ch.ALPN, string(list.vec8().b))
			}
		case 43:
			versions = u16list(br.vec8())
			ch.SupportedVersions = names(versions)
		case 45:
			for _, m := range br.vec8().b {
				ch.PSKModes = append(ch.PSKModes, int(m))
			}
		case 51:
			list := br.vec16()
			for len(list.b) > 0 && list.err == nil {
				g := list.u16()
				ch.KeyShares = append(ch.KeyShares, KeyShare{Group: u16name(g), KeyLen: len(list.vec16().b)})
			}
		case 27:
			list := br.vec8()
			for len(list.b) >= 2 {
				ch.CertCompression = append(ch.CertCompression, int(list.u16()))
			}
		case 28:
			ch.RecordSizeLimit = int(br.u16())
		case 21:
			ch.PaddingLen = len(body)
		case 41:
			ch.HasPSK = true
		case 42:
			ch.HasEarlyData = true
		case 35:
			ch.HasSessionTicket = true
		}
	}
	ch.JA3 = ja3String(ch.HelloVersion, ciphers, extIDs, groups, formats)
	sum := md5.Sum([]byte(ch.JA3))
	ch.JA3Hash = hex.EncodeToString(sum[:])
	ch.JA4, ch.JA4R, ch.JA4O, ch.JA4RO = ja4(ch, ciphers, extIDs, sigs, versions)
	return ch, nil
}

func decimalNoGREASE(vs []uint16) string {
	var parts []string
	for _, v := range vs {
		if !isGREASE(v) {
			parts = append(parts, strconv.Itoa(int(v)))
		}
	}
	return strings.Join(parts, "-")
}

// ja3String is SSLVersion,Ciphers,Extensions,EllipticCurves,PointFormats in
// decimal, GREASE removed (salesforce/ja3).
func ja3String(version string, ciphers, exts, groups, formats []uint16) string {
	v, _ := strconv.ParseUint(version, 16, 16)
	return strings.Join([]string{strconv.Itoa(int(v)), decimalNoGREASE(ciphers), decimalNoGREASE(exts),
		decimalNoGREASE(groups), decimalNoGREASE(formats)}, ",")
}

func hexNoGREASE(vs []uint16, drop ...uint16) []string {
	var out []string
outer:
	for _, v := range vs {
		if isGREASE(v) {
			continue
		}
		for _, d := range drop {
			if v == d {
				continue outer
			}
		}
		out = append(out, hex4(v))
	}
	return out
}

func sha12(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:12]
}

func isAlnum(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z'
}

// ja4 computes JA4 (FoxIO technical_details/JA4.md) and its raw and
// original-order variants, for TLS over TCP.
func ja4(ch *ClientHello, ciphers, exts, sigs, versions []uint16) (ja4, ja4r, ja4o, ja4ro string) {
	ver := uint16(0)
	for _, v := range versions {
		if !isGREASE(v) && v > ver {
			ver = v
		}
	}
	if ver == 0 {
		v, _ := strconv.ParseUint(ch.HelloVersion, 16, 16)
		ver = uint16(v)
	}
	verStr := map[uint16]string{0x0304: "13", 0x0303: "12", 0x0302: "11", 0x0301: "10", 0x0300: "s3", 0x0002: "s2", 0xfeff: "d1", 0xfefd: "d2", 0xfefc: "d3"}[ver]
	if verStr == "" {
		verStr = "00"
	}
	sni := "i"
	if ch.SNI != "" {
		sni = "d"
	}
	alpn := "00"
	if len(ch.ALPN) > 0 && ch.ALPN[0] != "" {
		a := ch.ALPN[0]
		if isAlnum(a[0]) && isAlnum(a[len(a)-1]) {
			alpn = string([]byte{a[0], a[len(a)-1]})
		} else {
			h := hex.EncodeToString([]byte(a))
			alpn = string([]byte{h[0], h[len(h)-1]})
		}
	}
	cs := hexNoGREASE(ciphers)
	allExt := hexNoGREASE(exts)
	count := func(n int) string { return fmt.Sprintf("%02d", min(n, 99)) }
	a := "t" + verStr + sni + count(len(cs)) + count(len(allExt)) + alpn

	sortedCS := append([]string(nil), cs...)
	sort.Strings(sortedCS)
	sortedExt := hexNoGREASE(exts, 0x0000, 0x0010)
	sort.Strings(sortedExt)
	sigList := strings.Join(hexNoGREASE(sigs), ",")

	part := func(list []string) string {
		if len(list) == 0 {
			return "000000000000"
		}
		return sha12(strings.Join(list, ","))
	}
	extPart := func(list []string) (raw, hashed string) {
		raw = strings.Join(list, ",")
		if sigList != "" {
			raw += "_" + sigList
		}
		if len(list) == 0 {
			return raw, "000000000000"
		}
		return raw, sha12(raw)
	}
	rawExt, hashExt := extPart(sortedExt)
	rawExtO, hashExtO := extPart(allExt)
	ja4 = a + "_" + part(sortedCS) + "_" + hashExt
	ja4r = a + "_" + strings.Join(sortedCS, ",") + "_" + rawExt
	ja4o = a + "_" + part(cs) + "_" + hashExtO
	ja4ro = a + "_" + strings.Join(cs, ",") + "_" + rawExtO
	return
}
