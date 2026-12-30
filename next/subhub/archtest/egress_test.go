package archtest

import (
	"slices"
	"testing"
)

func TestNoEgressForbidsHostDNSAndPacketSockets(t *testing.T) {
	CheckEgressCases(t, NoEgress(), []EgressCase{
		{Name: "lookup", Pkg: "engine", Src: `import "net"; var _, _ = net.LookupHost("upstream.example")`},
		{Name: "default resolver", Pkg: "engine", Src: `import "net"; var r = net.DefaultResolver`},
		{Name: "own resolver", Pkg: "engine", Src: `import n "net"; var r = &n.Resolver{PreferGo: true}`},
		{Name: "resolving an address", Pkg: "engine", Src: `import "net"; var _, _ = net.ResolveTCPAddr("tcp", "upstream.example:443")`},
		{Name: "packet socket", Pkg: "engine", Src: `import "net"; var _, _ = net.ListenPacket("udp", ":0")`},
		{Name: "udp socket", Pkg: "engine", Src: `import "net"; var _, _ = net.ListenUDP("udp", nil)`},
		{Name: "dial", Pkg: "engine", Src: `import "net"; var _, _ = net.Dial("tcp", "upstream.example:443")`},
		{Name: "address helpers", Pkg: "engine", Src: `import "net"; var a = net.JoinHostPort("h", "1"); var ip = net.ParseIP(a)`, Fine: true},
		{Name: "listener", Pkg: "engine", Src: `import "net"; var _, _ = net.Listen("tcp", "127.0.0.1:0")`, Fine: true},
	})
	names := NoEgress()["net"].Names
	for _, name := range []string{"LookupIP", "LookupAddr", "LookupCNAME", "LookupMX", "LookupNS", "LookupSRV", "LookupTXT", "LookupPort", "ListenIP"} {
		if !slices.Contains(names, name) {
			t.Errorf("net.%s is allowed", name)
		}
	}
}
