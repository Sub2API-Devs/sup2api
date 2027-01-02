package crypto

import "testing"

func TestProxyURLPolicyRefusesDisguisedAddresses(t *testing.T) {
	for _, tc := range []struct {
		host                     string
		blocked, blockedIfPrivOK bool
	}{
		{"8.8.8.8", false, false},
		{"proxy.example.com", false, false},
		{"10.proxy.example.com", false, false},
		{"0xproxy.example.com", false, false},
		{"代理.example.com", false, false},
		{"[2001:4860:4860::8888]", false, false},
		{"[::ffff:8.8.8.8]", false, false},
		{"[64:ff9b::808:808]", false, false},
		{"[2002:808:808::1]", false, false},

		{"127.1", true, true},
		{"127.0.1", true, true},
		{"0x7f.0.0.1", true, true},
		{"0x7f000001", true, true},
		{"0X7F.1", true, true},
		{"2130706433", true, true},
		{"169.254.43518", true, true},
		{"0177.0.0.1", true, true},
		{"010.0.0.1", true, true},
		{"127.0.0.0x1", true, true},
		{"127.1.", true, true},
		{"１２７.１", true, true},
		{"127。0。0。1", true, false},

		{"127.0.0.1", true, false},
		{"10.1.2.3", true, false},
		{"100.64.0.1", true, false},
		{"0.1.2.3", true, false},
		{"224.0.0.1", true, false},
		{"localhost", true, false},
		{"redis", true, false},
		{"[::]", true, false},
		{"[::1]", true, false},
		{"[fd12::1]", true, false},
		{"[fe80::1]", true, false},
		{"[ff02::1]", true, false},
		{"[::ffff:10.0.0.5]", true, false},
		{"[::7f00:1]", true, false},
		{"[64:ff9b::7f00:1]", true, false},
		{"[64:ff9b::a00:5]", true, false},
		{"[64:ff9b:1::808:808]", true, false},
		{"[2002:7f00:1::]", true, false},
		{"[2002:c0a8:101::1]", true, false},

		{"169.254.169.254", true, true},
		{"169.254.170.2", true, true},
		{"100.100.100.200", true, true},
		{"[fd00:ec2::254]", true, true},
		{"[fd00:ec2::23]", true, true},
		{"[::ffff:169.254.169.254]", true, true},
		{"[64:ff9b::a9fe:a9fe]", true, true},
		{"[64:ff9b:1::a9fe:a9fe]", true, true},
		{"[64:ff9b:1:a9fe:a9:fe00::]", true, true},
		{"[2002:a9fe:a9fe::1]", true, true},
		{"[2002:6464:64c8::]", true, true},
		{"metadata.google.internal", true, true},
		{"x.metadata.google.internal", true, true},
		{"metadata.goog.", true, true},
		{"metadata", true, true},
	} {
		for scheme, url := range map[string]string{"http": "http://" + tc.host + ":8080", "socks5h": "socks5h://u:p@" + tc.host + ":1080"} {
			if err := ValidateProxyURLPolicy(url, false); (err != nil) != tc.blocked {
				t.Errorf("%s %s: err=%v, want blocked=%v", scheme, tc.host, err, tc.blocked)
			}
			if err := ValidateProxyURLPolicy(url, true); (err != nil) != tc.blockedIfPrivOK {
				t.Errorf("%s %s with private allowed: err=%v, want blocked=%v", scheme, tc.host, err, tc.blockedIfPrivOK)
			}
		}
	}
}
