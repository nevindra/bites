// Package goredis is what the stores and the broker of this module have to know about the go-redis
// client they are given: it sends a command again when the reply is lost, and it may leave a
// context's deadline out of its reads and writes.
package goredis

import (
	"context"

	"github.com/redis/go-redis/v9"
)

// DeadlineWarning is what to say, after the name of the package that was given it, about a client
// whose Deadlines are known and not honoured.
const DeadlineWarning = "the client has ContextTimeoutEnabled off, so go-redis leaves a context's deadline out of its reads and writes: a server that stops answering holds a call for the client's ReadTimeout or WriteTimeout, each time it is sent, whatever the deadline says; set ContextTimeoutEnabled: true in the client's options"

// Deadlines reports whether c ends a read or a write at its context's deadline
// (ContextTimeoutEnabled), and whether c's options could be read at all: a type of the
// application's own is neither known nor honoured.
func Deadlines(c redis.UniversalClient) (honoured, known bool) {
	switch c := c.(type) {
	case *redis.Client:
		return c.Options().ContextTimeoutEnabled, true
	case *redis.ClusterClient:
		return c.Options().ContextTimeoutEnabled, true
	case *redis.Ring:
		return c.Options().ContextTimeoutEnabled, true
	}
	return false, false
}

// Once is a client whose scripts go-redis sends one time, whatever its MaxRetries says: a reply
// that was lost is the call's error, and the script has run once or not at all. It is for a script
// that must not run twice and carries nothing that would let it know it has. Give it to
// (*redis.Script).Run. A cluster's MOVED and ASK are still followed, since a node that answers one
// has run nothing.
type Once struct{ redis.UniversalClient }

// Eval is EVAL, sent one time.
func (o Once) Eval(ctx context.Context, script string, keys []string, args ...any) *redis.Cmd {
	return o.send(ctx, "eval", script, keys, args)
}

// EvalSha is EVALSHA, sent one time.
func (o Once) EvalSha(ctx context.Context, sha string, keys []string, args ...any) *redis.Cmd {
	return o.send(ctx, "evalsha", sha, keys, args)
}

func (o Once) send(ctx context.Context, name, script string, keys []string, args []any) *redis.Cmd {
	a := make([]any, 0, 3+len(keys)+len(args))
	a = append(a, name, script, len(keys))
	for _, k := range keys {
		a = append(a, k)
	}
	cmd := redis.NewCmd(ctx, append(a, args...)...)
	_ = o.Process(ctx, noRetry{cmd}) // the error is cmd's
	return cmd
}

// noRetry is a command go-redis does not send again (redis.Cmder.NoRetry).
type noRetry struct{ *redis.Cmd }

func (noRetry) NoRetry() bool { return true }
