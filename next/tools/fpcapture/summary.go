package main

import (
	"fmt"
	"io"
	"strings"
)

// Summarize prints the key fingerprints of a capture: per connection the
// proxy handshake, JA3/JA4, ALPN, groups, and per request the header order,
// body encoding and, for WebSocket sessions, the deflate offer, the client
// frame pattern and the control-frame sequence.
func Summarize(c *Capture, w io.Writer) {
	fmt.Fprintf(w, "capture %q client %q: %d connection(s)\n", c.Label, c.Client, len(c.Connections))
	for _, conn := range c.Connections {
		fmt.Fprintf(w, "\n#%d via %s", conn.Seq, conn.Via)
		if conn.Proxy != nil {
			fmt.Fprintf(w, " proxy=%s target=%s", conn.Proxy.Kind, conn.Proxy.Target)
			if conn.Proxy.Kind == "connect" {
				fmt.Fprintf(w, " lines=%q", conn.Proxy.Lines)
			} else {
				fmt.Fprintf(w, " methods=%v atyp=%d", conn.Proxy.Methods, conn.Proxy.ATYP)
			}
		}
		if conn.Error != "" {
			fmt.Fprintf(w, " error=%q", conn.Error)
		}
		fmt.Fprintln(w)
		if h := conn.TLS; h != nil {
			fmt.Fprintf(w, "  JA3 %s\n  JA4 %s  (JA4_o %s)\n", h.JA3Hash, h.JA4, h.JA4O)
			fmt.Fprintf(w, "  SNI %q ALPN %v versions %v groups %v key_shares %v\n", h.SNI, h.ALPN, h.SupportedVersions, h.SupportedGroups, h.KeyShares)
			fmt.Fprintf(w, "  extensions %s\n", strings.Join(extIDs(h), ","))
		}
		if conn.TLSNeg != nil {
			fmt.Fprintf(w, "  negotiated %s %s\n", conn.TLSNeg.Version, conn.TLSNeg.CipherSuite)
		}
		for _, ex := range conn.Exchanges {
			fmt.Fprintf(w, "  > %s -> %d\n    headers %s\n", ex.RequestLine, ex.Status, strings.Join(headerNames(ex.Headers), ", "))
			if ex.ContentEncoding != "" {
				fmt.Fprintf(w, "    content-encoding %s body %d -> %d", ex.ContentEncoding, ex.BodyLen, ex.DecodedLen)
				if ex.Zstd != nil {
					fmt.Fprintf(w, " zstd%+v", *ex.Zstd)
				}
				fmt.Fprintln(w)
			}
			if ex.Body != nil && ex.Body.JSON {
				fmt.Fprintf(w, "    body keys %v client_metadata %v\n", ex.Body.Keys, ex.Body.ClientMetadataKeys)
			}
			if ws := ex.WS; ws != nil {
				fmt.Fprintf(w, "    ws offered %q accepted %q\n    controls %v\n    client_end %q server_end %q\n",
					ws.OfferedExtensions, ws.AcceptedExtensions, ws.Controls, ws.ClientEnd, ws.ServerEnd)
				for _, m := range ws.Messages {
					if m.Dir != "c2s" {
						continue
					}
					typ := ""
					if m.Body != nil {
						typ = m.Body.Type
					}
					fmt.Fprintf(w, "    c2s %s %q frames=%d compressed=%v/%d wire=%v decoded=%v len=%d\n",
						m.Opcode, typ, m.Frames, m.Compressed, m.CompressedFrames, m.FragmentLens, m.DecodedFragmentLens, m.Len)
				}
			}
		}
		if conn.End != nil {
			fmt.Fprintf(w, "  end: first_closer=%s close_notify=%s tail=%v\n", conn.End.FirstCloser, conn.End.CloseNotify, conn.End.TailRecords)
		}
	}
}
