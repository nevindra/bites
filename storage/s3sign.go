package storage

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"mime"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

// This file is the whole of AWS Signature Version 4 that the S3 disk needs: signing a request with
// an Authorization header, and signing a URL with a query string (ADR 0106 says why not an SDK).
// The algorithm is https://docs.aws.amazon.com/AmazonS3/latest/API/sig-v4-authenticating-requests.html;
// the test of this package signs the documented example and compares the signature.

const (
	sigAlgorithm    = "AWS4-HMAC-SHA256"
	unsignedPayload = "UNSIGNED-PAYLOAD"
	emptyPayload    = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" // sha256 of ""
)

type signer struct {
	access, secret, token, region string
}

func hmacSHA256(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

func (s signer) key(date string) []byte {
	k := hmacSHA256([]byte("AWS4"+s.secret), date)
	k = hmacSHA256(k, s.region)
	k = hmacSHA256(k, "s3")
	return hmacSHA256(k, "aws4_request")
}

// uriEncode escapes everything except the unreserved characters, and "/" when slash is true, as
// SigV4 requires (net/url's encoders differ: they leave some characters alone).
func uriEncode(s string, slash bool) string {
	const hexd = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_', c == '.', c == '~':
			b.WriteByte(c)
		case c == '/' && slash:
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hexd[c>>4])
			b.WriteByte(hexd[c&15])
		}
	}
	return b.String()
}

// canonicalQuery is the query as SigV4 writes it: names and values encoded, sorted by name.
func canonicalQuery(q url.Values) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vs := append([]string(nil), q[k]...)
		sort.Strings(vs)
		for _, v := range vs {
			parts = append(parts, uriEncode(k, false)+"="+uriEncode(v, false))
		}
	}
	return strings.Join(parts, "&")
}

// trimAll implements AWS SigV4 Trimall: trims outer whitespace and collapses sequential spaces
// and tabs to a single space.
func trimAll(v string) string {
	v = strings.TrimSpace(v)
	var b strings.Builder
	inSpace := false
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c == ' ' || c == '\t' {
			if !inSpace {
				b.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		inSpace = false
		b.WriteByte(c)
	}
	return b.String()
}

// signature computes the signature of a canonical request. headers are lowercase names to values,
// and include host.
func (s signer) signature(method, canonPath, canonQuery string, headers map[string]string, payload string, t time.Time) (sig, signedHeaders, scope string) {
	names := make([]string, 0, len(headers))
	for n := range headers {
		names = append(names, n)
	}
	sort.Strings(names)
	var ch strings.Builder
	for _, n := range names {
		ch.WriteString(n + ":" + trimAll(headers[n]) + "\n")
	}
	signedHeaders = strings.Join(names, ";")
	canonical := strings.Join([]string{method, canonPath, canonQuery, ch.String(), signedHeaders, payload}, "\n")
	sum := sha256.Sum256([]byte(canonical))
	date := t.UTC().Format("20060102")
	scope = date + "/" + s.region + "/s3/aws4_request"
	toSign := strings.Join([]string{sigAlgorithm, t.UTC().Format("20060102T150405Z"), scope, hex.EncodeToString(sum[:])}, "\n")
	sig = hex.EncodeToString(hmacSHA256(s.key(date), toSign))
	return sig, signedHeaders, scope
}

// authorize returns the Authorization header value for a request whose headers (host and the
// x-amz-* headers, lowercase) are given.
func (s signer) authorize(method, canonPath, canonQuery string, headers map[string]string, payload string, t time.Time) string {
	sig, signed, scope := s.signature(method, canonPath, canonQuery, headers, payload, t)
	return sigAlgorithm + " Credential=" + s.access + "/" + scope + ", SignedHeaders=" + signed + ", Signature=" + sig
}

// presign returns the query string of a URL signed for d from t. headers must include host, and
// any other header the client is required to send (they become signed headers).
func (s signer) presign(method, canonPath string, q url.Values, headers map[string]string, d time.Duration, t time.Time) string {
	date := t.UTC().Format("20060102")
	names := make([]string, 0, len(headers))
	for n := range headers {
		names = append(names, n)
	}
	sort.Strings(names)
	qq := url.Values{}
	for k, v := range q {
		qq[k] = v
	}
	qq.Set("X-Amz-Algorithm", sigAlgorithm)
	qq.Set("X-Amz-Credential", s.access+"/"+date+"/"+s.region+"/s3/aws4_request")
	qq.Set("X-Amz-Date", t.UTC().Format("20060102T150405Z"))
	qq.Set("X-Amz-Expires", strconv.FormatInt(max(int64(d/time.Second), 1), 10))
	qq.Set("X-Amz-SignedHeaders", strings.Join(names, ";"))
	if s.token != "" {
		qq.Set("X-Amz-Security-Token", s.token)
	}
	cq := canonicalQuery(qq)
	sig, _, _ := s.signature(method, canonPath, cq, headers, unsignedPayload, t)
	return cq + "&X-Amz-Signature=" + sig
}

// typeOf is the content type a key has: the type of its extension, or application/octet-stream.
func typeOf(key string) string {
	if t := mime.TypeByExtension(path.Ext(key)); t != "" {
		return t
	}
	return "application/octet-stream"
}
