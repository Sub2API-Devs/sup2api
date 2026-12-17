package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Diff is one difference between a golden capture and a candidate.
type Diff struct {
	Path      string `json:"path"`
	Golden    string `json:"golden"`
	Candidate string `json:"candidate"`
}

// compareOpts tune what is compared.
type compareOpts struct {
	// ignore drops differences whose path contains any of these strings.
	ignore []string
	// bodyInput compares the number of input items too (off: the candidate
	// may be a different conversation).
	bodyInput bool
	// anyVia leaves the transport out of the connection key.
	anyVia bool
	// only keeps the connections whose key contains one of these strings.
	only []string
	// orderRandom are JA4s whose extension order is random per connection.
	orderRandom map[string]bool
	// socksHTTPProxy: on a connection through the SOCKS listener, a golden
	// HTTP CONNECT against a candidate SOCKS5 handshake is not a difference,
	// only the target is compared. The official HTTP client (reqwest
	// without its socks feature) speaks CONNECT to a socks5h:// proxy; the
	// helper speaks SOCKS5. Only the proxy sees this hop, the upstream sees
	// the same connection either way (design codex-ws-design.md §4).
	socksHTTPProxy bool
}

type differ struct {
	opts  compareOpts
	diffs []Diff
}

func render(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func (d *differ) eq(path string, golden, candidate any) {
	g, c := render(golden), render(candidate)
	if g == c {
		return
	}
	for _, ig := range d.opts.ignore {
		if ig != "" && strings.Contains(path, ig) {
			return
		}
	}
	d.diffs = append(d.diffs, Diff{Path: path, Golden: g, Candidate: c})
}

// connKey groups connections by what they were for: the first request, and
// whether it was a WebSocket upgrade. Values that differ per run (ids, keys,
// tokens, timestamps, salted ids) are never part of a key.
func connKey(c *Conn, anyVia bool) string {
	via := c.Via
	if anyVia {
		via = "*"
	}
	if len(c.Exchanges) == 0 {
		return via + " (no request)"
	}
	ex := c.Exchanges[0]
	k := via + " " + ex.Method + " " + ex.Path
	if ex.WS != nil {
		k += " [ws]"
	}
	return k
}

// Compare compares a candidate capture with a golden one, connection by
// connection (grouped by connKey, in order within a group).
func Compare(golden, candidate *Capture, opts compareOpts) []Diff {
	if opts.orderRandom == nil {
		opts.orderRandom = map[string]bool{}
	}
	for _, j := range golden.TLSOrderRandom {
		opts.orderRandom[j] = true
	}
	d := &differ{opts: opts}
	keep := func(k string) bool {
		if len(opts.only) == 0 {
			return true
		}
		for _, o := range opts.only {
			if o != "" && strings.Contains(k, o) {
				return true
			}
		}
		return false
	}
	group := func(c *Capture) (map[string][]*Conn, []string) {
		m := map[string][]*Conn{}
		var order []string
		for _, conn := range c.Connections {
			k := connKey(conn, opts.anyVia)
			if !keep(k) {
				continue
			}
			if _, ok := m[k]; !ok {
				order = append(order, k)
			}
			m[k] = append(m[k], conn)
		}
		return m, order
	}
	gm, gorder := group(golden)
	cm, corder := group(candidate)
	for _, k := range gorder {
		gs, cs := gm[k], cm[k]
		for i := 0; i < max(len(gs), len(cs)); i++ {
			path := fmt.Sprintf("conn[%s #%d]", k, i+1)
			switch {
			case i >= len(cs):
				d.eq(path, "present", "missing")
			case i >= len(gs):
				d.eq(path, "missing", "present")
			default:
				d.conn(path, gs[i], cs[i])
			}
		}
	}
	for _, k := range corder {
		if _, ok := gm[k]; !ok {
			d.eq(fmt.Sprintf("conn[%s]", k), "missing", fmt.Sprintf("%d connection(s)", len(cm[k])))
		}
	}
	return d.diffs
}

func (d *differ) conn(path string, g, c *Conn) {
	d.eq(path+".plain", g.Plain, c.Plain)
	if d.opts.socksHTTPProxy && g.Via == "socks5" && c.Via == "socks5" && g.Proxy != nil && c.Proxy != nil &&
		g.Proxy.Kind == "connect" && c.Proxy.Kind == "socks5" {
		d.eq(path+".proxy.target", g.Proxy.Target, c.Proxy.Target)
	} else {
		d.proxy(path+".proxy", g.Proxy, c.Proxy)
	}
	switch {
	case g.TLS == nil || c.TLS == nil:
		d.eq(path+".tls", g.TLS != nil, c.TLS != nil)
	default:
		d.hello(path+".tls", g.TLS, c.TLS)
	}
	for i := 0; i < max(len(g.Exchanges), len(c.Exchanges)); i++ {
		p := fmt.Sprintf("%s.exchange[%d]", path, i+1)
		if i >= len(g.Exchanges) || i >= len(c.Exchanges) {
			d.eq(p, i < len(g.Exchanges), i < len(c.Exchanges))
			continue
		}
		d.exchange(p, g.Exchanges[i], c.Exchanges[i])
	}
	if g.End != nil && c.End != nil {
		d.eq(path+".end.first_closer", g.End.FirstCloser, c.End.FirstCloser)
		d.eq(path+".end.close_notify", g.End.CloseNotify, c.End.CloseNotify)
	}
}

func (d *differ) proxy(path string, g, c *ProxyHS) {
	if g == nil || c == nil {
		d.eq(path, g != nil, c != nil)
		return
	}
	d.eq(path+".kind", g.Kind, c.Kind)
	d.eq(path+".lines", g.Lines, c.Lines)
	d.eq(path+".methods", g.Methods, c.Methods)
	d.eq(path+".method", g.Method, c.Method)
	d.eq(path+".command", g.Command, c.Command)
	d.eq(path+".atyp", g.ATYP, c.ATYP)
	d.eq(path+".target", g.Target, c.Target)
}

func extIDs(h *ClientHello) []string {
	out := make([]string, len(h.Extensions))
	for i, e := range h.Extensions {
		out[i] = e.ID
	}
	return out
}

func (d *differ) hello(path string, g, c *ClientHello) {
	d.eq(path+".ja4", g.JA4, c.JA4)
	d.eq(path+".extension_set", sortedCopy(extIDs(g)), sortedCopy(extIDs(c)))
	random := g.JA4 == c.JA4 && d.opts.orderRandom[g.JA4]
	if !random {
		d.eq(path+".ja3", g.JA3, c.JA3)
		d.eq(path+".ja4_o", g.JA4O, c.JA4O)
		d.eq(path+".extension_order", extIDs(g), extIDs(c))
	}
	d.eq(path+".record_version", g.RecordVersion, c.RecordVersion)
	d.eq(path+".hello_version", g.HelloVersion, c.HelloVersion)
	d.eq(path+".records", g.Records, c.Records)
	d.eq(path+".session_id_len", g.SessionIDLen, c.SessionIDLen)
	d.eq(path+".cipher_suites", g.CipherSuites, c.CipherSuites)
	d.eq(path+".compression_methods", g.Compression, c.Compression)
	cd := map[string]TLSExt{}
	for _, e := range c.Extensions {
		cd[e.ID] = e
	}
	for _, e := range g.Extensions {
		if o, ok := cd[e.ID]; ok && e.Name != greaseName {
			d.eq(path+".extension["+e.Name+"].data", e.Data, o.Data)
		}
	}
	d.eq(path+".sni", g.SNI, c.SNI)
	d.eq(path+".alpn", g.ALPN, c.ALPN)
	d.eq(path+".supported_groups", g.SupportedGroups, c.SupportedGroups)
	d.eq(path+".key_shares", g.KeyShares, c.KeyShares)
	d.eq(path+".signature_algorithms", g.SignatureAlgs, c.SignatureAlgs)
	d.eq(path+".signature_algorithms_cert", g.SignatureAlgsCert, c.SignatureAlgsCert)
	d.eq(path+".supported_versions", g.SupportedVersions, c.SupportedVersions)
	d.eq(path+".psk_key_exchange_modes", g.PSKModes, c.PSKModes)
	d.eq(path+".ec_point_formats", g.ECPointFormats, c.ECPointFormats)
	d.eq(path+".compress_certificate", g.CertCompression, c.CertCompression)
	d.eq(path+".record_size_limit", g.RecordSizeLimit, c.RecordSizeLimit)
	d.eq(path+".padding", g.PaddingLen > 0, c.PaddingLen > 0)
	d.eq(path+".pre_shared_key", g.HasPSK, c.HasPSK)
	d.eq(path+".early_data", g.HasEarlyData, c.HasEarlyData)
	d.eq(path+".session_ticket", g.HasSessionTicket, c.HasSessionTicket)
}

func sortedCopy(s []string) []string {
	out := append([]string(nil), s...)
	sort.Strings(out)
	return out
}

// Annotate marks, in every capture, the JA4s whose extension order differs
// between connections across all of them.
func Annotate(caps []*Capture) []string {
	orders := map[string]map[string]bool{}
	for _, c := range caps {
		for _, conn := range c.Connections {
			if conn.TLS == nil {
				continue
			}
			if orders[conn.TLS.JA4] == nil {
				orders[conn.TLS.JA4] = map[string]bool{}
			}
			orders[conn.TLS.JA4][strings.Join(extIDs(conn.TLS), ",")] = true
		}
	}
	var random []string
	for j, o := range orders {
		if len(o) > 1 {
			random = append(random, j)
		}
	}
	sort.Strings(random)
	for _, c := range caps {
		c.TLSOrderRandom = random
	}
	return random
}

func headerNames(hs []Header) []string {
	out := make([]string, len(hs))
	for i, h := range hs {
		out[i] = h.Name
	}
	return out
}

func (d *differ) exchange(path string, g, c *Exchange) {
	d.eq(path+".request_line", g.RequestLine, c.RequestLine)
	d.eq(path+".header_order", headerNames(g.Headers), headerNames(c.Headers))
	ch := map[string]Header{}
	for _, h := range c.Headers {
		ch[strings.ToLower(h.Name)] = h
	}
	for _, h := range g.Headers {
		o, ok := ch[strings.ToLower(h.Name)]
		if !ok {
			continue // reported by header_order
		}
		hp := path + ".header[" + strings.ToLower(h.Name) + "]"
		if h.Value != "" || o.Value != "" {
			d.eq(hp, h.Value, o.Value)
		} else if strings.EqualFold(h.Name, "cookie") {
			d.eq(hp+".shape", cookieNameSet(h.Shape), cookieNameSet(o.Shape))
		} else {
			d.eq(hp+".shape", h.Shape, o.Shape)
		}
	}
	d.eq(path+".content_encoding", g.ContentEncoding, c.ContentEncoding)
	d.eq(path+".transfer_encoding", g.TransferEncoding, c.TransferEncoding)
	if g.Zstd != nil && c.Zstd != nil {
		gz, cz := *g.Zstd, *c.Zstd
		gz.Blocks, cz.Blocks = "", ""
		d.eq(path+".zstd", gz, cz)
	}
	d.body(path+".body", g.Body, c.Body)
	if g.WS == nil || c.WS == nil {
		d.eq(path+".websocket", g.WS != nil, c.WS != nil)
		return
	}
	d.websocket(path+".ws", g.WS, c.WS)
}

func (d *differ) body(path string, g, c *BodyFeatures) {
	if g == nil || c == nil {
		d.eq(path, g != nil, c != nil)
		return
	}
	d.eq(path+".json", g.JSON, c.JSON)
	d.eq(path+".type", g.Type, c.Type)
	d.eq(path+".keys", g.Keys, c.Keys)
	d.eq(path+".client_metadata_keys", g.ClientMetadataKeys, c.ClientMetadataKeys)
	d.eq(path+".turn_metadata_keys", g.TurnMetadataKeys, c.TurnMetadataKeys)
	d.eq(path+".values", g.Values, c.Values)
	if d.opts.bodyInput {
		d.eq(path+".input_items", g.InputItems, c.InputItems)
	}
}

// minimalLenForm is the length encoding a minimal encoder uses.
func minimalLenForm(n int) int {
	switch {
	case n < 126:
		return 7
	case n <= 0xffff:
		return 16
	}
	return 64
}

func (d *differ) websocket(path string, g, c *WSSession) {
	d.eq(path+".offered_extensions", g.OfferedExtensions, c.OfferedExtensions)
	d.eq(path+".controls", g.Controls, c.Controls)
	d.eq(path+".client_end", g.ClientEnd, c.ClientEnd)
	frameShape := func(s *WSSession) []string {
		var out []string
		for _, f := range s.Frames {
			if f.Dir != "c2s" {
				continue
			}
			out = append(out, fmt.Sprintf("%s fin=%v rsv1=%v masked=%v minimal_len=%v", f.Opcode, f.Fin, f.RSV1, f.Masked,
				f.LenForm == minimalLenForm(f.Len)))
		}
		return out
	}
	d.eq(path+".client_frames", frameShape(g), frameShape(c))
	msgs := func(s *WSSession) []WSMessage {
		var out []WSMessage
		for _, m := range s.Messages {
			if m.Dir == "c2s" {
				out = append(out, m)
			}
		}
		return out
	}
	gm, cm := msgs(g), msgs(c)
	for i := 0; i < max(len(gm), len(cm)); i++ {
		p := fmt.Sprintf("%s.client_message[%d]", path, i+1)
		if i >= len(gm) || i >= len(cm) {
			d.eq(p, i < len(gm), i < len(cm))
			continue
		}
		a, b := gm[i], cm[i]
		d.eq(p+".opcode", a.Opcode, b.Opcode)
		d.eq(p+".frames", a.Frames, b.Frames)
		d.eq(p+".compressed", a.Compressed, b.Compressed)
		d.eq(p+".compressed_frames", a.CompressedFrames, b.CompressedFrames)
		d.eq(p+".fragment_sizes", fragmentPattern(a), fragmentPattern(b))
		d.eq(p+".close_code", a.CloseCode, b.CloseCode)
		d.body(p+".body", a.Body, b.Body)
	}
}

// fragmentPattern is the decoded size of every fragment but the last: what
// the sender's split threshold makes of a large message.
func fragmentPattern(m WSMessage) []int {
	lens := m.DecodedFragmentLens
	if lens == nil {
		lens = m.FragmentLens
	}
	if len(lens) <= 1 {
		return nil
	}
	return lens[:len(lens)-1]
}

// cookieNameSet sorts the names of a Cookie header's shape ("names=a;b"):
// the official client's reqwest cookie store (cookie_store without
// preserve_order) keeps them in std HashMaps, so their order is random per
// process (golden codex-0.178.0: __oailb;__cf_bm in one capture,
// __cf_bm;__oailb in another). The names and the header's position count.
func cookieNameSet(shape string) string {
	names, ok := strings.CutPrefix(shape, "names=")
	if !ok {
		return shape
	}
	list := strings.Split(names, ";")
	sort.Strings(list)
	return "names=" + strings.Join(list, ";")
}
