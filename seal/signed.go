package seal

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/coreapi"
)

// Signed URLs (ADR 0101): a URL bites signs with an expiry and checks before the Input is decoded,
// for a link that must not be forged or kept past its time. Signer.SignURL makes the URL,
// SignedURL checks it.

// The two query parameters a signed URL carries. They belong to the framework: a route behind
// SignedURL refuses a query field or a Provider's bundle that names either, and signing refuses a
// query that holds one.
const (
	signExpiresParam   = coreapi.SignExpiresParam
	signSignatureParam = coreapi.SignSignatureParam
)

// signedPrefix is the string the key of a Signer is derived with, so a key that is also used for
// something else (a session) signs nothing the other use would accept.
const signedPrefix = "bites/signed-url/v1"

const (
	// signedMACLen is the length of the signature, HMAC-SHA256 in full.
	signedMACLen = sha256.Size
	// signedMACText is its length in base64url without padding.
	signedMACText = 43
	// signedStack is the message the check builds on the stack; a longer one costs an allocation.
	signedStack = 1024
	// signedPairs is the query pairs the check sorts on the stack.
	signedPairs = 32
)

// Signer makes signed URLs and is the check SignedURL puts before a route (ADR 0101). Make one with
// NewSigner and keep it for the life of the app: it holds the keys, is safe for use by many
// goroutines, and changes nothing after it is made. The zero value has no key: SignURL on it
// returns an error and SignedURL refuses it.
//
// A signed URL names the method, the path, the query and the moment it stops being valid; the
// signature is HMAC-SHA256 over those, so a URL signed for one path or one parameter's value does
// not verify for another. It does not say who followed the link, and it does not make a link work
// once: whoever holds the URL may use it until it expires, as many times as they like. For a link
// that must work once, keep the state it changes (a reset link is signed together with a value
// the password change alters, such as the hash of the old password in the query, so the link dies
// with the change).
type Signer struct {
	keys []signKey
}

// signKey is one key as HMAC wants it: the inner and the outer block, made once.
type signKey struct {
	ipad, opad [sha256.BlockSize]byte
}

// NewSigner makes a Signer from keys, each a Key (32 random bytes), kept outside the source as any
// secret. The first key signs and every one verifies. A key is rotated in two deploys, as session
// keys are, because an instance that has not been updated yet answers 403 to a link signed with a
// key it does not have: add the new key after the old one and deploy, then move it first and
// deploy. Drop the old one once the last URL it signed has expired.
// Use keys of its own: it derives a key from each, so a key shared with a Sessions signs nothing
// the sessions accept, but one key for one job is what an agent keeps right.
//
// It panics, with a *RegistrationError naming the line, when no key is given, a key is all zeros
// (a placeholder), or two keys are the same.
func NewSigner(keys ...bites.Key) *Signer {
	const fn = "NewSigner"
	if msg := checkKeys(keys); msg != "" {
		refuse(fn, "%s", msg)
	}
	s := &Signer{}
	for _, k := range keys {
		h := hmac.New(sha256.New, k[:])
		h.Write([]byte(signedPrefix))
		sub := h.Sum(nil)
		var sk signKey
		copy(sk.ipad[:], sub)
		copy(sk.opad[:], sub)
		for j := range sk.ipad {
			sk.ipad[j] ^= 0x36
			sk.opad[j] ^= 0x5c
		}
		s.keys = append(s.keys, sk)
	}
	return s
}

// sign returns the signed form of path: path, then the query, then expires and signature
// parameters, as "/files/7?name=a.pdf&expires=1767225600&signature=...". SignURL calls it with the
// method, the path and the query its route reads; the host and the proxy's prefix are not signed,
// the path the app sees is (Request.PublicURL adds them).
//
//   - method is the method the link is followed with, upper case: "GET" for a link in a page or
//     a mail, "POST" for a one-click unsubscribe. A URL signed for GET also opens a HEAD request;
//     a URL signed for one method is refused on another. "HEAD" is refused: sign "GET".
//   - path starts with a slash and is as the client will send it, already percent-encoded: no
//     "?", "#", space, control or non-ASCII byte. It is signed as written, so a proxy that
//     rewrites the encoding of a path breaks the signature, and the link is then a 403.
//   - query holds the parameters the route reads, or nil. They are signed as encoded here, in
//     the order of Values.Encode. A client that re-encodes the query (writes %7E for ~) breaks
//     the signature the same way. It must not hold "expires" or "signature".
//   - expires is the moment the URL stops working, to the second (the sub-second part is
//     dropped). It is required: the zero Time, and a time before 1970, are refused, so no link is
//     signed to last for ever. There is no longest lifetime; a short one is what makes a link safe
//     to mail. A time already past is not refused, because signing does not know the app's clock
//     (Options.Clock); the URL is a 403 when it is followed.
//
// It returns an error, naming what to change, for any of those, and for a Signer with no key.
func (s *Signer) sign(method, path string, query url.Values, expires time.Time) (string, error) {
	switch {
	case s == nil || len(s.keys) == 0:
		return "", signError("the Signer has no key: make it with NewSigner")
	case !coreapi.IsToken(method) || method != strings.ToUpper(method):
		return "", signError("method %q is not an upper case HTTP method: give the one the link is followed with, as \"GET\"", method)
	case method == "HEAD":
		return "", signError("method is HEAD: sign \"GET\", which a HEAD request to the URL also passes")
	case !signablePath(path):
		return "", signError("path %q must start with a slash and be as a client sends it, with no \"?\", \"#\", space, control or non-ASCII byte: percent-encode it first", path)
	case expires.IsZero() || expires.Unix() <= 0 || expires.Unix() > 999999999999:
		return "", signError("expires is %v: give the moment the URL stops working, as time.Now().Add(time.Hour); a signed URL never lasts for ever", expires)
	}
	for _, name := range []string{signExpiresParam, signSignatureParam} {
		if _, ok := query[name]; ok {
			return "", signError("query holds %q, a parameter of the signature itself: rename the parameter", name)
		}
	}
	raw := query.Encode()
	if raw != "" {
		raw += "&"
	}
	raw += signExpiresParam + "=" + strconv.FormatInt(expires.Unix(), 10)
	var pairs [signedPairs]string
	var stack [signedStack]byte
	msg := signedMessage(stack[:0], s.keys[0], method, path, raw, pairs[:0])
	mac := s.keys[0].sum(msg)
	return path + "?" + canonicalOf(raw) + "&" + signSignatureParam + "=" + base64.RawURLEncoding.EncodeToString(mac[:]), nil
}

func signError(format string, args ...any) error {
	return fmt.Errorf("bites: SignURL: "+format, args...)
}

// canonicalOf is the canonical form of a raw query: its non-empty pairs, as written, in a stable
// order by key. Sign writes the URL in this form and the check signs this form of whatever came,
// so the order a client sends the pairs in does not matter, and the order of one key's values does.
func canonicalOf(raw string) string {
	var pairs [signedPairs]string
	return strings.Join(sortedPairs(raw, pairs[:0]), "&")
}

// sortedPairs appends the non-empty pairs of raw that are not the signature to dst and sorts them
// stably by key.
func sortedPairs(raw string, dst []string) []string {
	for raw != "" {
		p := raw
		if i := strings.IndexByte(raw, '&'); i >= 0 {
			p, raw = raw[:i], raw[i+1:]
		} else {
			raw = ""
		}
		if p == "" || pairKey(p) == signSignatureParam {
			continue
		}
		dst = append(dst, p)
	}
	slices.SortStableFunc(dst, func(a, b string) int { return strings.Compare(pairKey(a), pairKey(b)) })
	return dst
}

func pairKey(p string) string {
	if i := strings.IndexByte(p, '='); i >= 0 {
		return p[:i]
	}
	return p
}

// signedMessage builds what is signed after the key's inner block: method, path and the canonical
// query, one to a line. buf is the room on the stack, and the block comes first in it.
func signedMessage(buf []byte, k signKey, method, path, rawQuery string, pairs []string) []byte {
	buf = append(buf, k.ipad[:]...)
	if method == "HEAD" {
		method = "GET"
	}
	buf = append(buf, method...)
	buf = append(buf, '\n')
	buf = append(buf, path...)
	buf = append(buf, '\n')
	for i, p := range sortedPairs(rawQuery, pairs) {
		if i > 0 {
			buf = append(buf, '&')
		}
		buf = append(buf, p...)
	}
	return buf
}

// sum finishes the HMAC of a message that begins with the key's inner block.
func (k signKey) sum(msg []byte) [signedMACLen]byte {
	inner := sha256.Sum256(msg)
	var outer [sha256.BlockSize + signedMACLen]byte
	copy(outer[:], k.opad[:])
	copy(outer[sha256.BlockSize:], inner[:])
	return sha256.Sum256(outer[:])
}

// signablePath reports whether path is one a client can send as written.
func signablePath(p string) bool {
	if p == "" || p[0] != '/' {
		return false
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		if c <= ' ' || c >= 0x7f || c == '?' || c == '#' {
			return false
		}
		if c == '%' && (i+2 >= len(p) || !isHex(p[i+1]) || !isHex(p[i+2])) {
			return false
		}
	}
	return true
}

// check is the check SignedURL makes: nil for a request whose URL carries the "expires" and
// "signature" parameters sign made for its method, path and query and whose expiry is not past.
// A request with no signature is a 401 that wraps ErrNoCredential; one with a signature that is
// not good, or an expiry that has passed, is a 403.
func (s *Signer) check(ctx context.Context, req bites.Request) error {
	raw := req.RawQuery()
	var sig, exp string
	var nsig, nexp int
	for q := raw; q != ""; {
		p := q
		if i := strings.IndexByte(q, '&'); i >= 0 {
			p, q = q[:i], q[i+1:]
		} else {
			q = ""
		}
		switch k := pairKey(p); k {
		case signSignatureParam:
			nsig++
			sig = strings.TrimPrefix(p[len(k):], "=")
		case signExpiresParam:
			nexp++
			exp = strings.TrimPrefix(p[len(k):], "=")
		}
	}
	if nsig == 0 && nexp == 0 {
		return errURLNotSigned
	}
	var got [signedMACLen]byte
	if nsig != 1 || nexp != 1 || len(sig) != signedMACText {
		return errSignedInvalid
	}
	if n, err := base64.RawURLEncoding.Decode(got[:], []byte(sig)); err != nil || n != signedMACLen {
		return errSignedInvalid
	}
	var pairs [signedPairs]string
	var stack [signedStack]byte
	// The message is built once, after the first key's block, and the block is swapped for each key.
	msg := signedMessage(stack[:0], s.keys[0], req.Method(), req.Path(), raw, pairs[:0])
	ok := false
	for _, k := range s.keys {
		copy(msg, k.ipad[:])
		mac := k.sum(msg)
		if subtle.ConstantTimeCompare(mac[:], got[:]) == 1 {
			ok = true
		}
	}
	if !ok {
		return errSignedInvalid
	}
	at, err := strconv.ParseInt(exp, 10, 64)
	if err != nil || at <= 0 || exp[0] == '+' || exp[0] == '-' {
		return errSignedInvalid
	}
	if bites.Now(ctx).Unix() >= at {
		return &bites.StatusError{Status: 403, Message: "this signed URL expired at " + time.Unix(at, 0).UTC().Format(time.RFC3339) + ": ask for a new link"}
	}
	return nil
}

// errURLNotSigned is the answer to a URL that carries neither parameter: the same for every
// request, so made once.
var errURLNotSigned = coreapi.Absent("this URL is not signed: it needs the \"expires\" and \"signature\" parameters Signer.SignURL adds")

// errSignedInvalid is the answer to every URL whose signature cannot be trusted.
var errSignedInvalid error = &bites.StatusError{Status: 403, Message: "the signature of this URL does not match: the URL was changed, signed for another method or path, or signed with a key this app no longer has"}

// SignedURL makes the bites.Policy that allows a request whose "expires" and "signature" query
// parameters Signer.SignURL made for its method, path and query and whose expiry is not past
// (ADR 0101).
//
//	downloads := app.Require(seal.SignedURL(signer))
//
// A request with no signature is a 401 that wraps bites.ErrNoCredential, which is what lets
// bites.AnyOf offer a signed link or a token on one route. A signature that is present and does
// not match (the URL was changed, was signed for another method or path, or with a key the app no
// longer has), one that is malformed or repeated, and one whose expiry has passed are all a 403
// whose message says which, so the answer tells a forger nothing more than a client holding a
// real link needs. The expiry is read on the app's clock (bites.Options.Clock), so a test moves it
// with a bitetest clock.
//
// The two parameters belong to the framework: a route behind SignedURL whose Input reads a query
// field called "expires" or "signature" is refused, and bites.RejectUnknownQueryKeys lets them
// through. The API document states them as required query parameters, and 401 and 403. Make the
// links with Signer.SignURL(route, in, expires). It panics when s is nil or has no key.
func SignedURL(s *Signer) bites.Policy {
	where := coreapi.Where()
	if s == nil || len(s.keys) == 0 {
		coreapi.Fail("SignedURL: the Signer has no key: make one with seal.NewSigner(key) and give it here\n\tregistered at " + where)
	}
	return urlPolicy("seal.SignedURL", where, s, s.check)
}

// SignURL returns the signed URL of route for the values of in, valid until expires: the path and
// query Route.URL builds, signed by s for the route's method, then "expires" and "signature" added
// (ADR 0101, ADR 0107). It is the way to sign a URL of a typed route, because the route, and not a
// string written by hand, says the method, the path and the query that are signed, so the
// signature is for the route the app serves.
//
// It returns the *bites.LinkError Route.URL panics with, and one naming the fix when the route is
// not checked by SignedURL at all (a signature nothing checks protects nothing), or is checked by
// another Signer than s (its links would be a 403). Its own errors are returned for expires and
// for a Signer with no key; a route registered for HEAD is refused.
func (s *Signer) SignURL[In any](route bites.Route[In], in In, expires time.Time) (string, error) {
	link, err := coreapi.RouteParts(route, &in)
	if err != nil {
		return "", err
	}
	switch {
	case s == nil || len(s.keys) == 0:
		return "", signError("the Signer has no key: make it with NewSigner")
	case link.Signer == nil:
		return "", link.Fail("the route is not behind SignedURL, so a signature on its URL protects nothing: put seal.SignedURL(signer) among the policies of the route's Router, or use Route.URL")
	case link.Signer != any(s):
		return "", link.Fail("the route is checked by another Signer than this one, so its links would be a 403: sign with the Signer given to SignedURL")
	}
	return s.sign(link.Method, link.Path, link.Query, expires)
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}
