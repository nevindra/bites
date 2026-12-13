package bites

import (
	"bytes"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"unsafe"

	"github.com/nevindra/bites/internal/h1"
)

// hostPolicy is Options.Hosts checked and ready (ADR 0119): every entry normalised, the names
// lower-case without a trailing dot, the addresses and prefixes masked and unmapped. A request is
// matched against the entries in order, linearly: a few dozen entries are a few dozen comparisons
// of bytes, and nothing is allocated.
type hostPolicy struct {
	entries []hostEntry
	list    string // the entries as normalised, joined for the start-up log
	anyIP   bool   // some entry is an address or a prefix, so an IP-literal host is parsed
}

// hostEntry is one entry of Options.Hosts. Exactly one of name and ip says what it matches.
type hostEntry struct {
	name string       // a lower-case host name; for a wildcard, the suffix with its dot (".example.com")
	wild bool         // name is the suffix of *.name: one or more labels in front of it, never the apex
	ip   netip.Prefix // an address (a /32 or /128) or a prefix; valid only for an IP entry
	port int          // the only port matched; 0 matches any
}

// checkSignedHosts refuses a route behind SignedURL on an app with no Options.Hosts (ADR 0119): a
// signed link is given to a person (a reset mail, a download), so it is written as an absolute URL
// with Request.PublicURL, which with no list answers the Host the client sent, a name an attacker
// chose. Whether a handler calls PublicURL cannot be known at Registration, so the route that
// asks for signed links is the signal.
func (a *App) checkSignedHosts(cfg *routeConfig) error {
	if cfg.signer == nil || a.hosts != nil {
		return nil
	}
	return refusalf("the route is behind SignedURL, whose links are given to people as absolute URLs, and Options.Hosts is nil, so Request.PublicHost and PublicURL answer the Host the client sent, which an attacker can choose: set Options.Hosts to the hosts the app answers on")
}

// withHosts makes the app answer 421 to a request whose host list does not name (ADR 0119). New
// panics for an entry that could never match or that would match more than it says: see
// parseHostEntry.
func withHosts(list []string, where string) option {
	p := &hostPolicy{}
	seen := make(map[string]int, len(list))
	norm := make([]string, 0, len(list))
	for i, s := range list {
		e, key, msg := parseHostEntry(s)
		if msg != "" {
			panic(&RegistrationError{msg: fmt.Sprintf("Options.Hosts: Hosts[%d] %q %s", i, s, msg) + "\n\tregistered at " + where})
		}
		if j, dup := seen[key]; dup {
			panic(&RegistrationError{msg: fmt.Sprintf("Options.Hosts: Hosts[%d] %q is Hosts[%d] %q again once normalised (%s): list each host once", i, s, j, list[j], key) + "\n\tregistered at " + where})
		}
		seen[key] = i
		norm = append(norm, key)
		p.entries = append(p.entries, e)
		p.anyIP = p.anyIP || e.ip.IsValid()
	}
	p.list = strings.Join(norm, ", ")
	return func(a *App) { a.hosts = p; a.custom["hosts"] = true }
}

// parseHostEntry reads one entry of Options.Hosts: a host name, a wildcard *.name, an IPv4
// address, an IPv6 address in brackets, each with an optional :port, or an address prefix in CIDR
// notation without a port. It returns the entry, its normalised spelling (what a duplicate is
// found by and the start-up log shows), or the end of the refusal message saying what to write.
func parseHostEntry(s string) (e hostEntry, key, msg string) {
	switch {
	case s == "":
		return e, "", "is empty: list host names such as \"api.example.com\"; leave Hosts nil to serve every host"
	case strings.Contains(s, "://"):
		return e, "", "is a URL: list the host alone, such as \"api.example.com\", without a scheme or a path"
	case strings.ContainsRune(s, '@'):
		return e, "", "has a userinfo: list the host alone, without user@"
	case strings.ContainsRune(s, '%'):
		return e, "", "has a % sign: a Host never carries one (a percent-encoded name or an IPv6 zone); write the name or address as it is"
	}
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return e, "", "is not ASCII: write an internationalised name in its xn-- form, as a client sends it in Host"
		}
	}
	if i := strings.IndexByte(s, '/'); i >= 0 {
		pf, err := netip.ParsePrefix(s)
		if err != nil {
			if _, aerr := netip.ParseAddr(s[:i]); aerr == nil || strings.HasPrefix(s, "[") {
				return e, "", "is not a prefix: write an address prefix in CIDR notation without brackets or a port, such as \"10.0.0.0/8\" or \"fd00::/8\"; a prefix matches every port"
			}
			return e, "", "has a path: list the host alone, such as \"api.example.com\""
		}
		if pf.Addr().Is4In6() && pf.Bits() >= 96 {
			pf = netip.PrefixFrom(pf.Addr().Unmap(), pf.Bits()-96)
		}
		if pf.Bits() == 0 {
			return e, "", "matches every address, so it would refuse no IP-literal host: list the networks the callers that use an address reach the app on, such as the pod network \"10.0.0.0/8\""
		}
		pf = pf.Masked()
		e.ip = pf
		return e, pf.String(), ""
	}
	host, port := s, ""
	if strings.HasPrefix(s, "[") {
		end := strings.IndexByte(s, ']')
		if end < 0 {
			return e, "", "has a [ without its ]: write an IPv6 address in brackets, such as \"[::1]\" or \"[::1]:8080\""
		}
		host, port = s[1:end], s[end+1:]
		if port != "" && port[0] != ':' {
			return e, "", "has something after its ] that is not a port: write \"[::1]\" or \"[::1]:8080\""
		}
		addr, err := netip.ParseAddr(host)
		if err != nil || !addr.Is6() {
			return e, "", "has brackets around something that is not an IPv6 address: brackets are for an IPv6 address alone, such as \"[::1]\""
		}
		addr = addr.Unmap()
		e.ip = netip.PrefixFrom(addr, addr.BitLen())
	} else {
		switch strings.Count(s, ":") {
		case 0:
		case 1:
			i := strings.IndexByte(s, ':')
			host, port = s[:i], s[i:]
		default:
			if _, err := netip.ParseAddr(s); err == nil {
				return e, "", "is an IPv6 address without brackets: write it as \"[" + s + "]\", as a client sends it in Host"
			}
			return e, "", "has more than one colon: write a host with an optional :port, such as \"api.example.com:8443\""
		}
	}
	if port != "" {
		n, err := strconv.Atoi(port[1:])
		if err != nil || n < 1 || n > 65535 || port[1] == '+' || port[1] == '-' {
			return e, "", "has a port that is not one: write a port from 1 to 65535 after the colon, or none to match any port"
		}
		if n == 80 || n == 443 {
			return e, "", "names the port " + strconv.Itoa(n) + ", which a client leaves out of Host for its scheme's default, so it would refuse every browser: drop :" + strconv.Itoa(n) + ", since an entry without a port matches any port"
		}
		e.port = n
		port = ":" + strconv.Itoa(n)
	}
	if e.ip.IsValid() {
		if e.ip.Addr().Is4() { // an IPv4-mapped address in brackets, unmapped: the key of the IPv4 entry
			return e, e.ip.Addr().String() + port, ""
		}
		return e, "[" + e.ip.Addr().String() + "]" + port, ""
	}
	if host == "" {
		return e, "", "has no host before its port: write a host such as \"localhost:8080\""
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "*" {
		return e, "", "matches every host, which is what leaving Hosts nil does: list the hosts the app serves, or leave Hosts nil"
	}
	if strings.HasPrefix(host, "*.") {
		e.wild = true
		host = host[2:]
	}
	if strings.ContainsRune(host, '*') {
		return e, "", "has a * that is not the whole first label: a wildcard is written \"*.example.com\" and matches one or more labels in front of example.com"
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if e.wild {
			return e, "", "puts a wildcard over an address: list the address alone, or a prefix such as \"10.0.0.0/8\" for a range"
		}
		addr = addr.Unmap()
		e.ip = netip.PrefixFrom(addr, addr.BitLen())
		return e, addr.String() + port, ""
	}
	if msg := checkHostName(host); msg != "" {
		return e, "", msg
	}
	if e.wild {
		e.name = "." + host
		return e, "*." + host + port, ""
	}
	e.name = host
	return e, host + port, ""
}

// checkHostName says what is wrong with a host name, lower-cased and without its trailing dot, or
// "" when it is one: labels of letters, digits, '-' and '_', none empty, the last not all digits.
func checkHostName(host string) string {
	if host == "" {
		return "has no name: write a host such as \"api.example.com\""
	}
	labels := strings.Split(host, ".")
	for _, l := range labels {
		if l == "" {
			return "has an empty label: write a host such as \"api.example.com\", without two dots in a row or a dot in front"
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return fmt.Sprintf("has the character %q, which a host name never carries: write letters, digits, '-', '_' and dots", string(c))
			}
		}
	}
	last := labels[len(labels)-1]
	if strings.Trim(last, "0123456789") == "" {
		return "ends in a label of digits but is not an IPv4 address: write the address whole, such as \"10.0.0.7\", or a prefix such as \"10.0.0.0/8\""
	}
	return ""
}

// misdirected reports whether the request in head is for a host p does not list, and if so the
// detail of its 421. Both the head's host (the authority of an absolute-form or CONNECT target,
// else the Host header) and, when the target carried its own, the Host header must be listed; a
// request with no host at all is refused. It allocates only for a refusal.
func (p *hostPolicy) misdirected(head *h1.Request) (string, bool) {
	if len(head.Host) == 0 {
		return "the request names no host: send a Host header naming one this app serves (Options.Hosts)", true
	}
	if !p.allows(head.Host) {
		return misdirectedDetail(head.Host), true
	}
	if t := head.Target; len(t) > 0 && t[0] != '/' && !head.Asterisk {
		for _, h := range head.Headers {
			if len(h.Name) == 4 && foldEqBytes(h.Name, "host") && len(h.Value) > 0 && !p.allows(h.Value) {
				return misdirectedDetail(h.Value), true
			}
		}
	}
	return "", false
}

// lists reports whether host, a forwarded host a proxy wrote, is one the app serves: always when
// p is nil (Options.Hosts is not set), and otherwise when an entry matches it. It allocates
// nothing.
func (p *hostPolicy) lists(host string) bool {
	return p == nil || p.allows(unsafe.Slice(unsafe.StringData(host), len(host)))
}

// maxEchoedHost bounds the host a 421 repeats, so the answer does not grow with the head a client
// sends: a DNS name is at most 253 bytes.
const maxEchoedHost = 255

func misdirectedDetail(host []byte) string {
	if len(host) > maxEchoedHost {
		host = host[:maxEchoedHost]
	}
	return "the host " + strconv.Quote(string(host)) + " is not one this app serves: Options.Hosts does not list it"
}

// allows reports whether host, as a request carries it (a name, an IPv4 address or an IPv6
// address in brackets, each with an optional :port), is matched by an entry. A host that does not
// read as one of those matches nothing, and an address is matched only by an IP entry.
func (p *hostPolicy) allows(host []byte) bool {
	name, port, ok := splitHostPort(host)
	if !ok {
		return false
	}
	var addr netip.Addr
	isIP := host[0] == '['
	if !isIP && p.anyIP && name[len(name)-1] >= '0' && name[len(name)-1] <= '9' {
		// A name ending in a digit is an IPv4 address or a name no entry can be (checkHostName).
		if a, err := netip.ParseAddr(unsafe.String(unsafe.SliceData(name), len(name))); err == nil {
			addr, isIP = a.Unmap(), true
		}
	} else if isIP {
		a, err := netip.ParseAddr(unsafe.String(unsafe.SliceData(name), len(name)))
		if err != nil || !a.Is6() || a.Zone() != "" {
			return false
		}
		addr = a.Unmap()
	}
	if !isIP && name[len(name)-1] == '.' {
		name = name[:len(name)-1]
	}
	for i := range p.entries {
		e := &p.entries[i]
		if e.port != 0 && e.port != port {
			continue
		}
		switch {
		case isIP:
			if e.ip.IsValid() && e.ip.Contains(addr) {
				return true
			}
		case e.ip.IsValid():
		case e.wild:
			if head := len(name) - len(e.name); head > 0 && foldEqBytes(name[head:], e.name) && hostLabels(name[:head]) {
				return true
			}
		case len(name) == len(e.name) && foldEqBytes(name, e.name):
			return true
		}
	}
	return false
}

// hostLabels reports whether b is one or more non-empty labels of a host name, joined by dots:
// what a wildcard entry stands for. A Host may carry other characters (h1 reads a URI authority),
// and two dots in a row name no host.
func hostLabels(b []byte) bool {
	empty := true
	for _, c := range b {
		switch {
		case c == '.':
			if empty {
				return false
			}
			empty = true
		case hostLabelByte(c):
			empty = false
		default:
			return false
		}
	}
	return !empty
}

// splitHostPort splits a Host value into the host (without the brackets of an IPv6 address) and
// its port, 0 when it has none. ok is false for a value that is not a host and an optional port.
func splitHostPort(h []byte) (host []byte, port int, ok bool) {
	var rest []byte
	if len(h) > 0 && h[0] == '[' {
		end := bytes.IndexByte(h, ']')
		if end < 0 {
			return nil, 0, false
		}
		host, rest = h[1:end], h[end+1:]
	} else {
		host = h
		if i := bytes.IndexByte(h, ':'); i >= 0 {
			host, rest = h[:i], h[i:]
		}
	}
	if len(host) == 0 {
		return nil, 0, false
	}
	if len(rest) == 0 {
		return host, 0, true
	}
	if rest[0] != ':' || len(rest) == 1 || len(rest) > 6 {
		return nil, 0, false
	}
	for _, c := range rest[1:] {
		if c < '0' || c > '9' {
			return nil, 0, false
		}
		port = port*10 + int(c-'0')
	}
	if port == 0 || port > 65535 {
		return nil, 0, false
	}
	return host, port, true
}

// foldEqBytes reports whether b equals the lower-case ASCII s without regard to case.
func foldEqBytes(b []byte, s string) bool {
	if len(b) != len(s) {
		return false
	}
	for i := 0; i < len(b); i++ {
		c := b[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != s[i] {
			return false
		}
	}
	return true
}
