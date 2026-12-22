// Package redisfault breaks a test client's connection to Redis at a chosen point: the reply of a
// command the server ran is lost, or the server stops answering. A test gives Faults.Dialer to
// redis.Options.
package redisfault

import (
	"bytes"
	"context"
	"io"
	"net"
	"sync/atomic"
)

// Faults is what the connections of one client do wrong. The zero Faults does nothing wrong.
type Faults struct {
	lose  atomic.Pointer[[]byte]
	lost  atomic.Int32
	stall atomic.Bool
}

// LoseReply makes the reply of the next command whose bytes hold word be lost: the server runs the
// command, and the client reads the connection's end in place of the reply.
func (f *Faults) LoseReply(word string) {
	w := []byte(word)
	f.lose.Store(&w)
}

// Lost is how many replies have been lost.
func (f *Faults) Lost() int { return int(f.lost.Load()) }

// Stall makes every write be taken and sent nowhere while on, so no reply ever comes.
func (f *Faults) Stall(on bool) { f.stall.Store(on) }

// Dialer is a redis.Options.Dialer whose connections have the faults of f.
func (f *Faults) Dialer(ctx context.Context, network, addr string) (net.Conn, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	return &conn{Conn: c, f: f}, nil
}

type conn struct {
	net.Conn
	f      *Faults
	broken atomic.Bool
}

func (c *conn) Write(b []byte) (int, error) {
	if c.f.stall.Load() {
		return len(b), nil
	}
	if w := c.f.lose.Load(); w != nil && bytes.Contains(b, *w) && c.f.lose.CompareAndSwap(w, nil) {
		c.broken.Store(true)
	}
	return c.Conn.Write(b)
}

func (c *conn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if err == nil && c.broken.CompareAndSwap(true, false) {
		c.f.lost.Add(1)
		c.Conn.Close()
		return 0, io.EOF
	}
	return n, err
}
