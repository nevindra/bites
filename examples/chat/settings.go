package main

import (
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/nevindra/bites"
)

// Settings is everything the process reads from its environment. Every variable has a default that
// works for the Docker command in the README, so `go run .` against that container needs none.
type Settings struct {
	Listen      string       `env:"CHAT_ADDR" default:":8080"`
	DatabaseURL bites.Secret `env:"CHAT_DATABASE_URL" default:"postgres://postgres:chat@127.0.0.1:5432/postgres"`
	// TrustedProxies are the networks of the balancers in front, comma separated CIDRs. With none,
	// every client's address is the balancer's and the rate limit counts all clients as one.
	TrustedProxies []netip.Prefix `env:"CHAT_TRUSTED_PROXIES" default:""`
	// PublicURL is where clients reach the API, such as https://example.com/chat: no trailing
	// slash. It sets the API document's servers and the prefix of the Location of a new room.
	PublicURL bites.Opt[string] `env:"CHAT_PUBLIC_URL" validate:"url"`
	// RateLimit is the requests a minute each client may make.
	RateLimit int `env:"CHAT_RATE_LIMIT" default:"600" validate:"min=1"`
	// ShutdownDelay is how long readiness fails while traffic is still served, so a balancer stops
	// sending before the listeners close; ShutdownTimeout is the most the drain waits for requests.
	ShutdownDelay   time.Duration `env:"CHAT_SHUTDOWN_DELAY" default:"2s"`
	ShutdownTimeout time.Duration `env:"CHAT_SHUTDOWN_TIMEOUT" default:"25s"`
}

// Validate is the check across settings that tags cannot say.
func (s *Settings) Validate() error {
	if u := s.PublicURL.Or(""); strings.HasSuffix(u, "/") {
		return bites.Invalid(&s.PublicURL, "must have no trailing slash, such as https://example.com/chat")
	}
	return nil
}

// Prefix is the path of PublicURL, the prefix a proxy in front strips before the app sees a
// request: "/chat" for https://example.com/chat, "" without a PublicURL.
func (s Settings) Prefix() string {
	u, err := url.Parse(s.PublicURL.Or(""))
	if err != nil {
		return ""
	}
	return u.EscapedPath()
}
