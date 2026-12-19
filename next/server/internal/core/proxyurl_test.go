package core

import "testing"

func TestParseProxyURL(t *testing.T) {
	tests := []struct {
		name     string
		raw      string
		wantUser string
		wantPass string
		wantErr  bool
	}{
		{
			// Some providers put routing options in the username with "___":
			// it is the literal username, sent as is.
			name:     "triple underscore kept",
			raw:      "https://erio___accel.ipflygates.com___5001___gXJTnq2rsQhI2i:FgIkcAOi@host.clicodeplus.com:8443",
			wantUser: "erio___accel.ipflygates.com___5001___gXJTnq2rsQhI2i",
			wantPass: "FgIkcAOi",
		},
		{
			name:     "normal colon in password",
			raw:      "https://user:pass:with:colons@host:1080",
			wantUser: "user",
			wantPass: "pass:with:colons",
		},
		{
			name:     "no credentials",
			raw:      "socks5://host:1080",
			wantUser: "",
			wantPass: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec, err := ParseProxyURL(tt.raw)
			if (err != nil) != tt.wantErr {
				t.Errorf("ParseProxyURL() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if err != nil {
				return
			}
			if spec.Username != tt.wantUser {
				t.Errorf("Username = %q, want %q", spec.Username, tt.wantUser)
			}
			if spec.Password != tt.wantPass {
				t.Errorf("Password = %q, want %q", spec.Password, tt.wantPass)
			}
		})
	}
}

func TestMaskProxyPassword(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"a", "****"},
		{"1234", "****"},
		{"12345", "1****5"},
		{"abcdefg", "a****g"},
		{"FgIkcAOi", "Fg****Oi"},
		{"12345678901", "12****01"},
		{"session-us-001", "ses****001"},
	}
	for _, tt := range tests {
		if got := MaskProxyPassword(tt.in); got != tt.want {
			t.Errorf("MaskProxyPassword(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestFormatMaskedProxyURL(t *testing.T) {
	tests := []struct {
		protocol, host string
		port           int
		user, masked   string
		want           string
	}{
		{"http", "isp.decodo.com", 10148, "", "", "http://isp.decodo.com:10148"},
		{"http", "isp.decodo.com", 10148, "erio", "", "http://erio@isp.decodo.com:10148"},
		{"http", "isp.decodo.com", 10148, "erio", "Fg****Oi", "http://erio:Fg****Oi@isp.decodo.com:10148"},
		{"socks5", "isp.decodo.com", 1080, "", "Fg****Oi", "socks5://:Fg****Oi@isp.decodo.com:1080"},
		{"http", "::1", 8080, "u@x", "p#****1", "http://u%40x:p%23****1@[::1]:8080"},
	}
	for _, tt := range tests {
		if got := FormatMaskedProxyURL(tt.protocol, tt.host, tt.port, tt.user, tt.masked); got != tt.want {
			t.Errorf("FormatMaskedProxyURL(%q,%q,%d,%q,%q) = %q, want %q",
				tt.protocol, tt.host, tt.port, tt.user, tt.masked, got, tt.want)
		}
	}
}
