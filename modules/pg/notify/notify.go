// Package notify is a realtime.Broker over Postgres LISTEN and NOTIFY: a realtime.Topics made
// with realtime.NewTopics and this Broker reaches the WebSockets and event streams of every
// instance of an application that shares one Postgres (ADR 0081).
//
// One connection of each instance does LISTEN on one channel and carries every Topic, so a Socket
// and a Topic cost no database connection. Publishing uses a pool. The package handles what an
// application gets wrong by hand: a payload over Postgres's limit is a *realtime.PayloadError and never cut, a
// LISTEN connection that drops is reopened with a growing pause and each attempt logged, and a
// Topic is told when notifications may have been missed. It depends on github.com/jackc/pgx/v5.
//
// A Broker is a Component (ADR 0079, ADR 0081): give it to app.Manage and the app starts Run before
// it listens, feeds /readyz with Ready (false while the LISTEN connection is down), and calls Close
// after the drain. There is no go statement to write and no readiness callback to wire:
//
//	broker := notify.New(notify.Options{URL: cfg.DatabaseURL})
//	rooms := realtime.NewTopics("room.", broker, realtime.TopicsOptions[Line]{})
//	app.Manage(broker)
package notify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/pg/internal/checkhook"
	"github.com/nevindra/bites/realtime"
)

func init() {
	checkhook.NotifyTarget = func(notifier any, name string, payload []byte) (string, string, bool, error) {
		b, ok := notifier.(*Broker)
		if !ok {
			return "", "", false, nil
		}
		if err := b.Accepts(name); err != nil {
			return "", "", true, fmt.Errorf("pg/notify: %w", err)
		}
		if b.isClosed() {
			return "", "", true, ErrClosed
		}
		if n := len(name) + 1 + len(payload); n > MaxNotification {
			return "", "", true, &realtime.PayloadError{Name: name, Size: len(payload), Limit: MaxNotification - len(name) - 1}
		}
		if err := checkText(name, payload); err != nil {
			return "", "", true, err
		}
		return b.opt.Channel, name + "\n" + string(payload), true, nil
	}
}

// MaxNotification is the largest notification Postgres accepts, in bytes: the payload must be
// shorter than 8000. The notification here is the Topic's name, a newline and the encoded message.
const MaxNotification = 7999

// maxName is the longest Topic name carried, so a name cannot take the notification's room.
const maxName = 255

// ErrClosed is returned by Publish after Close, or after Run ended, and is what the Fail of a
// subscription receives when the Broker ends under it. It wraps realtime.ErrBrokerClosed, so
// errors.Is finds either.
var ErrClosed = fmt.Errorf("pg/notify: the Broker is closed: %w", realtime.ErrBrokerClosed)

// Options are the settings of New.
type Options struct {
	// URL is the Postgres connection string of the LISTEN connection, and of the publishing pool
	// when Pool is nil. It is a bites.Secret, so it never prints in a log: read it with config.Load
	// into a bites.Secret field, or wrap a string with bites.NewSecret. URL or Config is
	// required, and not both.
	URL bites.Secret
	// Config is the connection of the LISTEN connection, and of the publishing pool when Pool is
	// nil, for a program that already holds one: give pool.ConnConfig() of the pg.Pool to listen
	// on the database the pool reaches. A field set on a parsed config (ConnConfig.Database) is
	// read as set, where its ConnString still names what was first parsed. The Broker copies it.
	Config *pgx.ConnConfig
	// Channel is the Postgres channel every Topic is carried on. Instances that share Topics
	// must use the same one; applications that share a database must use different ones.
	// Empty means "bites". It is at most 63 bytes, a Postgres identifier.
	Channel string
	// Pool is what Publish sends its notification through: the application's *pg.Pool, a
	// *pgxpool.Pool, or anything with the Exec of pgx. Nil means the Broker opens its own from URL
	// or Config, and Close closes it; a Pool given here is the caller's, and Close leaves it open.
	Pool Execer
	// Log receives each lost connection and each retry. Nil means slog.Default().
	Log *slog.Logger
	// MinBackoff and MaxBackoff bound the pause before a reconnect: it starts at MinBackoff,
	// doubles with each attempt up to MaxBackoff, and has 20% of jitter so instances
	// that lost the database together do not return together. It starts over at MinBackoff
	// only once a connection has listened for MaxBackoff, so one that drops as soon as it
	// listens is not retried ten times a second. Zero means 100ms and 10s.
	MinBackoff, MaxBackoff time.Duration
	// PublishTimeout bounds one Publish, the wait for the pool and the round trip. Zero means 5s.
	PublishTimeout time.Duration
	// KeepAlive is how often an idle LISTEN connection is checked with a query, and how long that
	// query and the LISTEN itself are given to answer, so a connection a firewall dropped without
	// a reset is noticed. Zero means 30s.
	KeepAlive time.Duration
}

// Broker implements realtime.Broker over Postgres.
type Broker struct {
	opt     Options
	pool    Execer
	ownPool *pgxpool.Pool // the pool the Broker opened, which Close closes; nil for the caller's

	mu        sync.RWMutex
	subs      map[string]map[*subscriber]struct{}
	listening bool
	closed    bool
	refused   error    // why Postgres refused auth/permission on the LISTEN connection; nil while live
	prefixes  []string // of the Topics made on this Broker

	running   atomic.Bool
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	closeOnce sync.Once
}

// ComponentName is "pgnotify", which makes it a Component of the app.
func (b *Broker) ComponentName() string { return "pgnotify" }

type subscriber struct {
	deliver func([]byte)
	gap     func()
	fail    func(error)
	missed  bool // notifications may have been missed since it subscribed
}

// New returns a Broker; it connects nothing until Run. It panics, naming the line that called it,
// when URL is empty or does not parse, Channel is over 63 bytes, is not valid UTF-8 or holds a
// NUL, or a duration is negative.
func New(o Options) *Broker {
	_, file, line, _ := runtime.Caller(1)
	where := fmt.Sprintf("%s:%d", filepath.Base(file), line)
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("pg/notify.New: %s\n\tregistered at %s", fmt.Sprintf(format, args...), where))
	}
	var cfg *pgxpool.Config
	switch {
	case o.URL.Reveal() == "" && o.Config == nil:
		fail("URL and Config are empty: give the Postgres connection string as a bites.Secret, such as bites.NewSecret(\"postgres://user:pass@host/db\"), or the *pgx.ConnConfig of the pool, pool.ConnConfig()")
	case o.URL.Reveal() != "" && o.Config != nil:
		fail("URL and Config are both given: give one, since the two could name different databases")
	case o.Config != nil:
		c, err := pgxpool.ParseConfig("")
		if err != nil {
			fail("the pool config could not be made: %v", err)
		}
		o.Config = o.Config.Copy()
		c.ConnConfig = o.Config.Copy()
		cfg = c
	default:
		c, err := pgxpool.ParseConfig(o.URL.Reveal())
		if err != nil {
			// pgx's own words can quote the URL with its password, so the message is ours.
			fail("URL is not a Postgres connection string: give postgres://user:password@host:5432/database; a user or password that holds @ : / ? # or a space must be percent-encoded (%%40 %%3A %%2F %%3F %%23 %%20), and the port must be a number")
		}
		o.Config = c.ConnConfig.Copy()
		cfg = c
	}
	if o.Channel == "" {
		o.Channel = "bites"
	}
	if len(o.Channel) > 63 || !utf8.ValidString(o.Channel) || bytes.IndexByte([]byte(o.Channel), 0) >= 0 {
		fail("Channel %q is not a Postgres identifier: give at most 63 bytes of valid UTF-8 and no NUL", o.Channel)
	}
	if o.MinBackoff < 0 || o.MaxBackoff < 0 || o.PublishTimeout < 0 || o.KeepAlive < 0 {
		fail("a duration is negative: give a positive time, or zero for the default")
	}
	if o.MinBackoff == 0 {
		o.MinBackoff = 100 * time.Millisecond
	}
	if o.MaxBackoff == 0 {
		o.MaxBackoff = 10 * time.Second
	}
	if o.MaxBackoff < o.MinBackoff {
		fail("MaxBackoff %v is below MinBackoff %v: give a maximum at least the minimum", o.MaxBackoff, o.MinBackoff)
	}
	if o.PublishTimeout == 0 {
		o.PublishTimeout = 5 * time.Second
	}
	if o.KeepAlive == 0 {
		o.KeepAlive = 30 * time.Second
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	b := &Broker{opt: o, pool: o.Pool, subs: map[string]map[*subscriber]struct{}{}, done: make(chan struct{})}
	b.ctx, b.cancel = context.WithCancel(context.Background())
	if b.pool == nil {
		// pgxpool.NewWithConfig opens no connection: the first Publish does.
		p, err := pgxpool.NewWithConfig(context.Background(), cfg)
		if err != nil {
			fail("the publishing pool could not be made: %v", err)
		}
		b.pool, b.ownPool = p, p
	}
	return b
}

// Accepts reports whether name can be carried: not empty, at most 255 bytes, valid UTF-8, no
// newline (the separator in the notification) and no NUL.
func (b *Broker) Accepts(name string) error {
	switch {
	case name == "":
		return errors.New("the name is empty")
	case len(name) > maxName:
		return fmt.Errorf("the name is %d bytes, over %d: a notification is limited to %d bytes and the name takes its room", len(name), maxName, MaxNotification)
	case !utf8.ValidString(name):
		return errors.New("the name is not valid UTF-8")
	case bytes.ContainsAny([]byte(name), "\n\x00"):
		return errors.New(`the name has a newline or a NUL, which the notification cannot carry: use letters, digits and ".", "-", "_", ":"`)
	}
	return nil
}

// Publish sends payload to every instance listening on the channel, this one included, with
// pg_notify on the pool. The notification is the name, a newline and the payload, and it must be at
// most MaxNotification bytes: a larger one is a *realtime.PayloadError whose Limit is what the name
// leaves the payload (MaxNotification less the name and the newline), and nothing is sent. It
// returns when Postgres has accepted the notification; delivery follows when the listeners read it. Notifications of one publisher that wait for each Publish arrive in order.
// Once the Broker is closed it returns ErrClosed, whatever the payload.
func (b *Broker) Publish(ctx context.Context, name string, payload []byte) error {
	if err := b.Accepts(name); err != nil {
		return fmt.Errorf("pg/notify: %w", err)
	}
	if b.isClosed() {
		return ErrClosed
	}
	if n := len(name) + 1 + len(payload); n > MaxNotification {
		return &realtime.PayloadError{Name: name, Size: len(payload), Limit: MaxNotification - len(name) - 1}
	}
	if err := checkText(name, payload); err != nil {
		return err
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, b.opt.PublishTimeout)
	defer cancel()
	if _, err := b.pool.Exec(ctx, "SELECT pg_notify($1, $2)", b.opt.Channel, name+"\n"+string(payload)); err != nil {
		if unreachable(parent, err) {
			if b.isClosed() { // Close closed the pool under this Publish
				return fmt.Errorf("pg/notify: NOTIFY %q: %w: %w", name, ErrClosed, err)
			}
			return fmt.Errorf("pg/notify: NOTIFY %q: %w: %w", name, realtime.ErrBrokerDown, err)
		}
		return fmt.Errorf("pg/notify: NOTIFY %q: %w", name, err)
	}
	return nil
}

// unreachable reports whether a failed statement says Postgres could not be reached or did not
// answer in time, which is realtime.ErrBrokerDown: an answer from the server (a *pgconn.PgError) and
// a caller that gave up (its own context done) are not.
func unreachable(caller context.Context, err error) bool {
	var pg *pgconn.PgError
	return !errors.As(err, &pg) && caller.Err() == nil
}

// checkText refuses a payload Postgres cannot carry.
func checkText(name string, payload []byte) error {
	if !utf8.Valid(payload) || bytes.IndexByte(payload, 0) >= 0 {
		return fmt.Errorf("pg/notify: the payload for %q is not text Postgres can carry (invalid UTF-8 or a NUL): send JSON", name)
	}
	return nil
}

func (b *Broker) isClosed() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.closed
}

// Execer is what PublishTx sends its notification through: the Exec of a pgx connection. A pgx.Tx,
// a *pgxpool.Conn, a *pgx.Conn and a *pgxpool.Pool all satisfy it. It is an alias of the interface
// written out, not a new named type, so that a consumer that wants to take a Broker as an interface
// (modules/pg/jobs does, as its Notifier) writes the same method signature without importing this
// package: a named interface in a signature is a different type from the one another package
// declares, even with the same methods.
type Execer = interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// PublishTx is Publish sent through tx, usually the application's pgx.Tx, instead of the pool:
// Postgres delivers the notification to every instance listening on the channel when tx commits,
// and drops it when tx rolls back, so a notification exists exactly when the write it announces
// does and a crash between the commit and a Publish cannot lose it. Within one transaction,
// Postgres sends identical notifications (same name and payload) once. The checks are Publish's
// (Accepts, MaxNotification as a *realtime.PayloadError, UTF-8 and NUL, ErrClosed after Close) and
// are made before tx is used. It has no timeout of its own: the statement runs in the caller's
// transaction under ctx, and PublishTimeout does not apply. The Broker does not begin, commit or
// roll back tx. A Topic does not call this; an application or a module that writes in a
// transaction does.
func (b *Broker) PublishTx(ctx context.Context, tx Execer, name string, payload []byte) error {
	if err := b.Accepts(name); err != nil {
		return fmt.Errorf("pg/notify: %w", err)
	}
	if b.isClosed() {
		return ErrClosed
	}
	if n := len(name) + 1 + len(payload); n > MaxNotification {
		return &realtime.PayloadError{Name: name, Size: len(payload), Limit: MaxNotification - len(name) - 1}
	}
	if err := checkText(name, payload); err != nil {
		return err
	}
	if tx == nil {
		return errors.New("pg/notify: PublishTx: tx is nil: give the transaction the notification belongs to, such as the pgx.Tx that pool.Begin(ctx) returned")
	}
	if _, err := tx.Exec(ctx, "SELECT pg_notify($1, $2)", b.opt.Channel, name+"\n"+string(payload)); err != nil {
		return fmt.Errorf("pg/notify: NOTIFY %q in the transaction: %w", name, err)
	}
	return nil
}

// Subscribe registers sub for name. Nothing is sent to Postgres: the one LISTEN connection
// already carries every name and the Broker keeps the ones with a subscriber. A subscription
// made while the connection is down, or that the connection was lost under, is told by sub.Gap
// once the connection is back and listening. A name Accepts refuses delivers nothing, is logged
// at Error and ends the subscription with sub.Fail, since a Topic never asks for one. A Broker
// that is closed, or whose Run ended, ends it with sub.Fail(ErrClosed), which wraps
// realtime.ErrBrokerClosed: a lost connection is never a failure, since Run opens it again until
// it ends. Deliveries and gaps run on Run's goroutine, so neither may call Close, which waits for
// Run to return.
func (b *Broker) Subscribe(name string, sub realtime.Subscriber) func() {
	if err := b.Accepts(name); err != nil {
		b.opt.Log.Error("pg/notify: Subscribe for a name Accepts refuses, which delivers nothing; call Accepts first, as realtime.Topics does", "name", name, "err", err)
		if sub.Fail != nil {
			sub.Fail(fmt.Errorf("pg/notify: the name %q is not carried: %w", name, err))
		}
		return func() {}
	}
	s := &subscriber{deliver: sub.Deliver, gap: sub.Gap, fail: sub.Fail}
	if s.deliver == nil {
		s.deliver = func([]byte) {}
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		if s.fail != nil {
			s.fail(ErrClosed)
		}
		return func() {}
	}
	if err := b.refused; err != nil {
		b.mu.Unlock()
		if s.fail != nil {
			s.fail(err)
		}
		return func() {}
	}
	s.missed = !b.listening
	if b.subs[name] == nil {
		b.subs[name] = map[*subscriber]struct{}{}
	}
	b.subs[name][s] = struct{}{}
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		delete(b.subs[name], s)
		if len(b.subs[name]) == 0 {
			delete(b.subs, name)
		}
		b.mu.Unlock()
	}
}

// ReservePrefix implements realtime.PrefixRegistry: it remembers the prefix of a Topics made on
// this Broker for as long as the Broker lives, and refuses one that begins another's or is begun
// by it, since a key of one family would be a name of the other. NewTopics calls it and panics with
// the error. The families of another process on the same channel cannot be seen.
func (b *Broker) ReservePrefix(prefix string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, p := range b.prefixes {
		if strings.HasPrefix(p, prefix) || strings.HasPrefix(prefix, p) {
			return fmt.Errorf("the prefix %q and the prefix %q of another Topics on this Broker begin one with the other, so a key of one family is a name of the other: give each family a prefix that no other family's prefix begins with, such as \"room.\" and \"lobby.\", or make the family once and share it", prefix, p)
		}
	}
	b.prefixes = append(b.prefixes, prefix)
	return nil
}

// Ready reports whether the LISTEN connection is live: false before Run has connected and while the
// connection is being re-made, true once it is listening. It is what makes the Broker a
// bites.Readier, so an app that was given it with app.Manage fails /readyz while this instance
// cannot hear, and a Topics uses it to tell ErrBrokerDown from another failure. It reads a flag and
// does no I/O.
func (b *Broker) Ready() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.listening
}

// Run keeps the LISTEN connection until ctx is done or Close is called, and then returns nil. A
// connection that cannot be made or that drops is retried after a pause that grows from MinBackoff
// to MaxBackoff, each failure logged at Warn with the error and the pause, and each success at
// Info. It returns an error only when called twice, and ErrClosed when Close came first, without
// connecting. When it returns, the Broker is closed: every subscription's Fail is called with
// ErrClosed, and Publish returns ErrClosed. It is the Broker's Run facet: app.Manage runs it on
// its own goroutine for the life of the app, so an application does not call it.
func (b *Broker) Run(ctx context.Context) error {
	if !b.running.CompareAndSwap(false, true) {
		return errors.New("pg/notify: Run is already running, or has run: one Broker has one LISTEN loop")
	}
	defer close(b.done)
	if b.isClosed() {
		return ErrClosed
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		select {
		case <-b.ctx.Done():
			stop()
		case <-ctx.Done():
		}
	}()
	defer b.shutdown()
	pause := b.opt.MinBackoff
	for ctx.Err() == nil {
		since, err := b.listen(ctx)
		b.setListening(false)
		if ctx.Err() != nil {
			return nil
		}
		if !since.IsZero() && time.Since(since) >= b.opt.MaxBackoff {
			pause = b.opt.MinBackoff
		}
		wait := pause + time.Duration(rand.Int64N(int64(pause)/5+1))
		if refusal(err) {
			err = b.refuse(err)
			b.opt.Log.Error("pg/notify: Postgres refused the LISTEN connection, so this instance hears nothing; retrying", "err", err, "channel", b.opt.Channel, "retry_in", wait)
		} else {
			b.opt.Log.Warn("pg/notify: the LISTEN connection ended", "err", err, "retry_in", wait)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
		pause = min(pause*2, b.opt.MaxBackoff)
	}
	return nil
}

// refusal reports whether Postgres refused authentication or permission on the LISTEN connection
// (SQLSTATE 28P01 invalid_password, 28000 invalid_authorization_specification, 42501
// insufficient_privilege), matching redis/broker and natsbroker.
func refusal(err error) bool {
	var pg *pgconn.PgError
	if !errors.As(err, &pg) {
		return false
	}
	switch pg.Code {
	case "28P01", "28000", "42501":
		return true
	}
	return false
}

// refuse ends every subscription because Postgres refused the LISTEN connection, and returns the
// error they were ended with, which a Subscribe fails with until LISTEN succeeds again.
func (b *Broker) refuse(cause error) error {
	err := fmt.Errorf("pg/notify: Postgres refused the LISTEN connection for channel %q, so this instance hears nothing: check the role credentials and permissions: %w: %w", b.opt.Channel, realtime.ErrBrokerDown, cause)
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return err
	}
	b.refused = err
	var failed []func(error)
	for _, set := range b.subs {
		for s := range set {
			if s.fail != nil {
				failed = append(failed, s.fail)
			}
		}
	}
	b.subs = map[string]map[*subscriber]struct{}{}
	b.mu.Unlock()
	for _, f := range failed {
		f(err)
	}
	return err
}

// shutdown closes the Broker: Publish and Subscribe are refused from now on, Ready is false and
// every subscription's Fail is called, once. Run calls it as it returns, on the goroutine that
// delivers, so no Deliver or Gap runs while or after a Fail does.
func (b *Broker) shutdown() {
	b.mu.Lock()
	b.closed = true
	b.listening = false
	var failed []func(error)
	for _, set := range b.subs {
		for s := range set {
			if s.fail != nil {
				failed = append(failed, s.fail)
			}
		}
	}
	b.subs = map[string]map[*subscriber]struct{}{}
	b.mu.Unlock()
	for _, f := range failed {
		f(ErrClosed)
	}
}

func (b *Broker) setListening(up bool) {
	b.mu.Lock()
	b.listening = up
	if up {
		b.refused = nil
	}
	var gaps []func()
	if up {
		for _, set := range b.subs {
			for s := range set {
				if s.missed {
					s.missed = false
					if s.gap != nil {
						gaps = append(gaps, s.gap)
					}
				}
			}
		}
	} else {
		for _, set := range b.subs {
			for s := range set {
				s.missed = true
			}
		}
	}
	b.mu.Unlock()
	for _, g := range gaps {
		g()
	}
}

// listen holds one connection until it fails; since is when it began to listen, zero if it never
// did.
func (b *Broker) listen(ctx context.Context) (since time.Time, err error) {
	cfg := b.opt.Config.Copy()
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = map[string]string{}
	}
	// A statement_timeout the database or the role sets is for queries. This connection only waits,
	// and the context of each statement on it is what bounds it.
	cfg.RuntimeParams["statement_timeout"] = "0"
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return since, err
	}
	defer func() {
		cctx, ccancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		_ = conn.Close(cctx)
		ccancel()
	}()
	lctx, lcancel := context.WithTimeout(ctx, b.opt.KeepAlive)
	_, err = conn.Exec(lctx, "LISTEN "+pgx.Identifier{b.opt.Channel}.Sanitize())
	lcancel()
	if err != nil {
		return since, fmt.Errorf("LISTEN, which is given KeepAlive to answer: %w", err)
	}
	since = time.Now()
	b.setListening(true)
	b.opt.Log.Info("pg/notify: listening", "channel", b.opt.Channel, "database", b.opt.Config.Database, "host", b.opt.Config.Host)
	for {
		wctx, cancel := context.WithTimeout(ctx, b.opt.KeepAlive)
		n, err := conn.WaitForNotification(wctx)
		cancel()
		switch {
		case err == nil:
			b.dispatch(n.Payload)
		case ctx.Err() != nil:
			return since, ctx.Err()
		case errors.Is(err, context.DeadlineExceeded):
			// Idle for KeepAlive: a query tells a live connection from one that was dropped
			// without a reset.
			pctx, cancel := context.WithTimeout(ctx, b.opt.KeepAlive)
			_, err := conn.Exec(pctx, "SELECT 1")
			cancel()
			if err != nil {
				return since, fmt.Errorf("the keep-alive query failed: %w", err)
			}
		default:
			return since, err
		}
	}
}

// dispatch hands a notification to the subscribers of its Topic. The list is copied and the
// lock released first, because a delivery can close a slow Socket, which leaves its Topic, which
// calls the stop of a subscription.
func (b *Broker) dispatch(payload string) {
	name, data, ok := splitNotification(payload)
	if !ok {
		b.opt.Log.Warn("pg/notify: a notification on the channel is not one of ours (no topic name); another writer uses this channel", "channel", b.opt.Channel, "bytes", len(payload))
		return
	}
	b.mu.RLock()
	var list []*subscriber
	for s := range b.subs[name] {
		list = append(list, s)
	}
	b.mu.RUnlock()
	for _, s := range list {
		s.deliver([]byte(data))
	}
}

func splitNotification(p string) (name, data string, ok bool) {
	for i := 0; i < len(p); i++ {
		if p[i] == '\n' {
			return p[:i], p[i+1:], true
		}
	}
	return "", "", false
}

// Close stops Run, waits for it to return, ends every subscription's delivery (each one's Fail is
// called with ErrClosed) and closes the pool if the Broker opened it. Publish returns ErrClosed
// afterwards, and a Run that has not started returns ErrClosed without connecting. It is safe to
// call more than once. A Deliver or a Gap must not call it.
func (b *Broker) Close() error {
	b.closeOnce.Do(func() {
		// closed is set before running is read, so a Run this does not wait for sees it.
		b.mu.Lock()
		b.closed = true
		b.mu.Unlock()
		b.cancel()
		if b.running.Load() {
			<-b.done
		}
		b.shutdown() // the subscriptions of a Broker that no Run ended
		if b.ownPool != nil {
			b.ownPool.Close()
		}
	})
	return nil
}

var (
	_ realtime.Broker = (*Broker)(nil)
	_ bites.Runner    = (*Broker)(nil)
	_ bites.Readier   = (*Broker)(nil)
	_ io.Closer       = (*Broker)(nil)
)
