package bites

import "testing"

func TestAnOriginIsAHostAndAPortAndNothingAHostNeverCarries(t *testing.T) {
	for _, s := range []string{
		"https://app.example.com", "http://localhost:5173", "HTTPS://App.Example.com", "https://xn--bcher-kva.example",
		"https://my_host.internal", "https://example.com.", "https://10.0.0.1:8443", "https://[::1]", "https://[2001:db8::1]:65535",
	} {
		if why := badOrigin(s); why != "" {
			t.Errorf("%q is refused: %s", s, why)
		}
	}
	for _, s := range []string{
		"https://a\rb", "https://a\nb", "https://a\x00", "https://a\x7f", `https://a\b`, "https://a;b", "https://a,b", "https://bücher.example",
		"https://foo:bar:80", "https://::1", "https://a:b]", "https://a]", "https://example.com:+80", "https://example.com:-1",
		"https://example.com:0", "https://example.com:65536", "https://example.com:", "https://:80",
		"https://[::1:8080", "https://[::1]x", "https://[::1]:", "https://[10.0.0.1]", "https://[fe80::1%25eth0]", "https://[]",
		"https://.example.com", "https://a..b.com", "https://..", "https://example.com..",
	} {
		if badOrigin(s) == "" {
			t.Errorf("%q is taken for a full origin", s)
		}
	}
}

func TestAskingWhetherALowerCaseOriginIsOneAllocatesNothing(t *testing.T) {
	for _, s := range []string{"https://app.example.com:8443", "https://[2001:db8::1]:443"} {
		if n := testing.AllocsPerRun(100, func() { badOrigin(s) }); n != 0 {
			t.Errorf("badOrigin(%q) allocates %v times", s, n)
		}
	}
}
