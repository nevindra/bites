package storage

import "testing"

func TestSigV4TrimAll(t *testing.T) {
	for in, want := range map[string]string{
		"":              "",
		"   ":           "",
		"abc":           "abc",
		"  a  b  ":      "a b",
		"a\t\t b":       "a b",
		"\t a \t  b \t": "a b",
		"a b c":         "a b c",
	} {
		if got := trimAll(in); got != want {
			t.Errorf("trimAll(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCanonicalHost(t *testing.T) {
	for _, tc := range []struct {
		scheme, host, want string
	}{
		{"https", "S3.Example.COM:443", "s3.example.com"},
		{"https", "S3.Example.COM:8443", "s3.example.com:8443"},
		{"https", "S3.Example.COM:80", "s3.example.com:80"},
		{"http", "S3.Example.COM:80", "s3.example.com"},
		{"http", "S3.Example.COM:9000", "s3.example.com:9000"},
		{"http", "S3.Example.COM:443", "s3.example.com:443"},
		{"https", "[2001:DB8::1]:443", "[2001:db8::1]"},
		{"https", "[2001:DB8::1]:8443", "[2001:db8::1]:8443"},
		{"http", "[::1]:80", "[::1]"},
		{"http", "LOCALHOST", "localhost"},
	} {
		if got := canonicalHost(tc.scheme, tc.host); got != tc.want {
			t.Errorf("canonicalHost(%q, %q) = %q, want %q", tc.scheme, tc.host, got, tc.want)
		}
	}
}
