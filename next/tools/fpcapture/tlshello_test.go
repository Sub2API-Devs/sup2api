package main

import (
	"encoding/hex"
	"os"
	"strings"
	"testing"
)

func loadHello(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	b, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The ClientHello of FoxIO-LLC/ja4 pcap/sigalg-grease.pcapng (a Chrome
// hello with GREASE in the signature algorithms, spanning two TCP
// segments); the JA4 is FoxIO's own baseline for that capture
// (zeek/testing/Baseline/tests.ja4-tls-grease/output). The JA3 string was
// computed by an independent script from the same bytes.
func TestClientHelloFingerprints(t *testing.T) {
	ch, err := ParseRecords(loadHello(t, "clienthello-sigalg-grease.hex"))
	if err != nil {
		t.Fatal(err)
	}
	if ch.JA4 != "t13d1517h2_8daaf6152771_cb7bf5808d99" {
		t.Errorf("JA4 = %s", ch.JA4)
	}
	const ja3 = "771,4865-4866-4867-49195-49199-49196-49200-52393-52392-49171-49172-156-157-47-53," +
		"65037-16-23-51-17613-65281-10-13-35-43-11-51764-45-0-5-27-18,4588-29-23-24,0"
	if ch.JA3 != ja3 || ch.JA3Hash != "2cd149ce869b7ee2a404f6149b4b41b7" {
		t.Errorf("JA3 = %s (%s)", ch.JA3, ch.JA3Hash)
	}
	if ch.CipherSuites[0] != greaseName || ch.Extensions[0].Name != greaseName {
		t.Errorf("GREASE not normalised: %v %v", ch.CipherSuites[0], ch.Extensions[0])
	}
	if len(ch.ALPN) != 2 || ch.ALPN[0] != "h2" || ch.ALPN[1] != "http/1.1" {
		t.Errorf("ALPN = %v", ch.ALPN)
	}
	if ch.SNI == "" || len(ch.KeyShares) < 2 || ch.KeyShares[1].Group != "11ec" || ch.KeyShares[1].KeyLen != 1216 {
		t.Errorf("SNI %q key shares %+v", ch.SNI, ch.KeyShares)
	}
	if ch.Records != 1 || ch.HandshakeLen+4+5 != 2039 {
		t.Errorf("records %d handshake %d", ch.Records, ch.HandshakeLen)
	}
	for _, e := range ch.Extensions {
		if (e.Name == "key_share" || e.Name == "server_name" || e.Name == "padding") && e.Data != "" {
			t.Errorf("volatile extension %s kept its body", e.Name)
		}
	}
}

// The worked example of technical_details/JA4.md: its JA4_r lists give the
// documented hashes.
func TestJA4Hashes(t *testing.T) {
	ciphers := "002f,0035,009c,009d,1301,1302,1303,c013,c014,c02b,c02c,c02f,c030,cca8,cca9"
	exts := "0005,000a,000b,000d,0012,0015,0017,001b,0023,002b,002d,0033,4469,ff01_0403,0804,0401,0503,0805,0501,0806,0601"
	if got := sha12(ciphers); got != "8daaf6152771" {
		t.Errorf("JA4_b = %s", got)
	}
	if got := sha12(exts); got != "e5627efa2ab1" {
		t.Errorf("JA4_c = %s", got)
	}
}

func TestReadClientHelloRejectsNonTLS(t *testing.T) {
	if _, err := ParseRecords([]byte("GET / HTTP/1.1\r\n\r\n")); err == nil {
		t.Fatal("plain HTTP parsed as a ClientHello")
	}
}

func TestGREASE(t *testing.T) {
	for _, v := range []uint16{0x0a0a, 0x1a1a, 0xfafa} {
		if !isGREASE(v) {
			t.Errorf("%04x", v)
		}
	}
	for _, v := range []uint16{0x0a1a, 0x1301, 0xca34} {
		if isGREASE(v) {
			t.Errorf("%04x", v)
		}
	}
}
