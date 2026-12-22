package notify_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pg/notify"
	"github.com/nevindra/bites/realtime"
)

// pgURL is the Postgres the integration tests use. They are skipped without it, with a message
// naming the variable, so a run with no database says what it left out.
func pgURL(t *testing.T) string {
	t.Helper()
	u := os.Getenv("BITES_PG_URL")
	if u == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI is set, so a missing service is a failure and not a skip: " + "BITES_PG_URL names no Postgres, so this test that needs one is skipped; for example BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres")
		}
		t.Skip("BITES_PG_URL names no Postgres, so this test that needs one is skipped; for example BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres")
	}
	return u
}

// logBuf is a log destination safe for the goroutines of the tests.
type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.b.Write(p) }
func (l *logBuf) String() string              { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }
func (l *logBuf) logger() *slog.Logger        { return slog.New(slog.NewTextHandler(l, nil)) }

var chanSeq atomic.Int32

// newBroker returns a started Broker on a channel of its own to the test, so tests that share a
// database do not hear each other. A second Broker for the same instance set passes the channel.
func newBroker(t *testing.T, url, channel string, o notify.Options) *notify.Broker {
	t.Helper()
	o.URL, o.Channel = bites.NewSecret(url), channel
	if o.MinBackoff == 0 {
		o.MinBackoff, o.MaxBackoff = 20*time.Millisecond, 100*time.Millisecond
	}
	b := notify.New(o)
	go b.Run(context.Background())
	t.Cleanup(func() { b.Close() })
	waitFor(t, "the broker to listen", b.Ready)
	return b
}

func channelName(t *testing.T) string { return fmt.Sprintf("t%d_%d", os.Getpid(), chanSeq.Add(1)) }

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// ---- no database needed

func TestAPublishOverThePostgresLimitIsAnErrorNamingTheLimitAndTheSizeAndSendsNothing(t *testing.T) {
	// The pool is lazy, so this reaches no database: the size is checked before the pool is used.
	b := notify.New(notify.Options{URL: bites.NewSecret("postgres://nobody@127.0.0.1:1/none")})
	defer b.Close()
	payload := bytes.Repeat([]byte("x"), 8000-len("room.1")-1) // the notification is 8000 bytes
	// room.1 and its newline leave 7999 - 7 = 7992 bytes: the payload above is one more.
	var pe *realtime.PayloadError
	err := b.Publish(context.Background(), "room.1", payload)
	if !errors.As(err, &pe) || pe.Name != "room.1" || pe.Size != len(payload) || pe.Limit != notify.MaxNotification-len("room.1")-1 {
		t.Fatalf("a notification of 8000 bytes returned %#v, want a *realtime.PayloadError whose Limit is what the name leaves", err)
	}
	err = b.Publish(context.Background(), "room.1", append(payload, 'x'))
	if !errors.As(err, &pe) || pe.Size != len(payload)+1 {
		t.Fatalf("a notification of 8001 bytes returned %v", err)
	}
}

// The reference page quotes the refusal of a notification one byte over the limit.
func TestAPayloadErrorFromPgNotifyHoldsThePayloadSizeAndTheRemainingLimit(t *testing.T) {
	b := notify.New(notify.Options{URL: bites.NewSecret("postgres://nobody@127.0.0.1:1/none")})
	defer b.Close()
	name := "room.1"
	err := b.Publish(context.Background(), name, bytes.Repeat([]byte{'x'}, notify.MaxNotification-len(name)))
	var pe *realtime.PayloadError
	if !errors.As(err, &pe) || pe.Size != 7993 || pe.Limit != 7992 {
		t.Fatalf("Publish = %v", err)
	}
	page, rerr := os.ReadFile("../../../docs/reference/pgnotify.md")
	if rerr != nil {
		t.Fatal(rerr)
	}
	if !strings.Contains(string(page), "`"+err.Error()+"`") {
		t.Errorf("docs/reference/pgnotify.md does not quote `%s`", err)
	}
}

func TestAPayloadPostgresCannotCarryIsRefusedBeforeItIsSent(t *testing.T) {
	b := notify.New(notify.Options{URL: bites.NewSecret("postgres://nobody@127.0.0.1:1/none")})
	defer b.Close()
	for _, p := range [][]byte{{'a', 0, 'b'}, {0xff, 0xfe}} {
		if err := b.Publish(context.Background(), "t", p); err == nil || !strings.Contains(err.Error(), "send JSON") {
			t.Errorf("payload %q returned %v", p, err)
		}
	}
}

func TestANameTheBrokerCannotCarryIsNotAccepted(t *testing.T) {
	b := notify.New(notify.Options{URL: bites.NewSecret("postgres://nobody@127.0.0.1:1/none")})
	defer b.Close()
	for name, want := range map[string]string{
		"":                       "the name is empty",
		"a\nb":                   "newline",
		strings.Repeat("n", 256): "256 bytes, over 255",
		"bad\xffname":            "not valid UTF-8",
	} {
		if err := b.Accepts(name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Accepts(%q) = %v, want it to say %q", name, err, want)
		}
	}
	if err := b.Accepts("room.7"); err != nil {
		t.Errorf("Accepts(room.7) = %v", err)
	}
}

func TestNewRefusesAnOptionThatCannotWorkNamingTheLine(t *testing.T) {
	for name, tc := range map[string]struct {
		o    notify.Options
		want string
	}{
		"no url":         {notify.Options{}, "pg/notify.New: URL and Config are empty: give the Postgres connection string as a bites.Secret"},
		"a bad url":      {notify.Options{URL: bites.NewSecret("postgres://ana:hunter2@h:port/d")}, "URL is not a Postgres connection string: give postgres://user:password@host:5432/database"},
		"url and config": {notify.Options{URL: bites.NewSecret("postgres://h/d"), Config: mustConfig(t, "postgres://h/e")}, "URL and Config are both given: give one"},
		"long channel":   {notify.Options{URL: bites.NewSecret("postgres://h/d"), Channel: strings.Repeat("c", 64)}, "is not a Postgres identifier: give at most 63 bytes"},
		"channel bytes":  {notify.Options{URL: bites.NewSecret("postgres://h/d"), Channel: "bad\xffname"}, "is not a Postgres identifier: give at most 63 bytes of valid UTF-8"},
		"backoff":        {notify.Options{URL: bites.NewSecret("postgres://h/d"), MinBackoff: time.Second, MaxBackoff: time.Millisecond}, "MaxBackoff 1ms is below MinBackoff 1s"},
		"negative":       {notify.Options{URL: bites.NewSecret("postgres://h/d"), KeepAlive: -1}, "a duration is negative"},
	} {
		func() {
			defer func() {
				r, _ := recover().(string)
				if !strings.Contains(r, tc.want) || !strings.Contains(r, "\n\tregistered at notify_test.go:") || strings.Contains(r, "hunter2") {
					t.Errorf("%s: panic %q, want %q and the line", name, r, tc.want)
				}
			}()
			notify.New(tc.o)
		}()
	}
}

func TestSocketOwnersRefuseABrokerNameItDoesNotCarry(t *testing.T) {
	b := notify.New(notify.Options{URL: bites.NewSecret("postgres://nobody@127.0.0.1:1/none")})
	defer b.Close()
	defer func() {
		r := recover()
		if r == nil || !strings.Contains(fmt.Sprint(r), "the broker does not carry this name: the name has a newline") {
			t.Fatalf("panic %v", r)
		}
	}()
	realtime.NewSocketOwners("a\nb", b, realtime.SocketOwnersOptions{})
}

func TestAModuleImportsOnlyTheExportedCore(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", ".").Output()
	if err != nil {
		t.Skip(err)
	}
	// The core's packages the module reaches are listed as dependencies; only its own internal
	// imports would be a fault, and Go would allow them by path (ADR 0070).
	src, _ := os.ReadFile("notify.go")
	if strings.Contains(string(src), "bites/internal") {
		t.Errorf("notify.go imports the core's internal packages:\n%s", out)
	}
}

// ---- against a real Postgres

type line struct {
	Text string `json:"text"`
}

func TestARealPostgresAcceptsANotificationOf7999BytesAndRefusesOneOf8000(t *testing.T) {
	url := pgURL(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "SELECT pg_notify('bites_limit', $1)", strings.Repeat("x", notify.MaxNotification)); err != nil {
		t.Fatalf("Postgres refused %d bytes, so MaxNotification is too high: %v", notify.MaxNotification, err)
	}
	if _, err := conn.Exec(ctx, "SELECT pg_notify('bites_limit', $1)", strings.Repeat("x", notify.MaxNotification+1)); err == nil {
		t.Fatalf("Postgres accepted %d bytes, so MaxNotification is too low", notify.MaxNotification+1)
	}
	// And through the Broker, which sends the 7999 and refuses the 8000 itself.
	b := newBroker(t, url, channelName(t), notify.Options{})
	got := make(chan int, 1)
	b.Subscribe("n", realtime.Subscriber{Deliver: func(p []byte) { got <- len(p) }})
	if err := b.Publish(ctx, "n", bytes.Repeat([]byte("x"), notify.MaxNotification-2)); err != nil {
		t.Fatal(err)
	}
	select {
	case n := <-got:
		if n != notify.MaxNotification-2 {
			t.Fatalf("delivered %d bytes", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the largest notification never arrived")
	}
	if err := b.Publish(ctx, "n", bytes.Repeat([]byte("x"), notify.MaxNotification-1)); err == nil {
		t.Fatal("8000 bytes were sent")
	}
}

func TestAPublishOnOneInstanceReachesBothInstancesInOrderAndTheOwnOnceEach(t *testing.T) {
	url, ch := pgURL(t), channelName(t)
	a, b := newBroker(t, url, ch, notify.Options{}), newBroker(t, url, ch, notify.Options{})
	var mu sync.Mutex
	var gotA, gotB []string
	a.Subscribe("room.1", realtime.Subscriber{Deliver: func(p []byte) { mu.Lock(); gotA = append(gotA, string(p)); mu.Unlock() }})
	b.Subscribe("room.1", realtime.Subscriber{Deliver: func(p []byte) { mu.Lock(); gotB = append(gotB, string(p)); mu.Unlock() }})
	b.Subscribe("room.2", realtime.Subscriber{Deliver: func(p []byte) { t.Errorf("room.2 heard %s", p) }})
	const n = 50
	for i := range n {
		if err := a.Publish(context.Background(), "room.1", []byte(fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "both to hear all", func() bool { mu.Lock(); defer mu.Unlock(); return len(gotA) == n && len(gotB) == n })
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	for i := range n {
		if gotA[i] != fmt.Sprint(i) || gotB[i] != fmt.Sprint(i) {
			t.Fatalf("out of order or doubled at %d: A %v B %v", i, gotA, gotB)
		}
	}
	if len(gotA) != n || len(gotB) != n {
		t.Fatalf("A heard %d, B heard %d, want %d each", len(gotA), len(gotB), n)
	}
}

func TestTwoInstancesPublishingAtOnceAreHeardInTheSameOrderByBoth(t *testing.T) {
	url, ch := pgURL(t), channelName(t)
	a, b := newBroker(t, url, ch, notify.Options{}), newBroker(t, url, ch, notify.Options{})
	var mu sync.Mutex
	var gotA, gotB []string
	a.Subscribe("t", realtime.Subscriber{Deliver: func(p []byte) { mu.Lock(); gotA = append(gotA, string(p)); mu.Unlock() }})
	b.Subscribe("t", realtime.Subscriber{Deliver: func(p []byte) { mu.Lock(); gotB = append(gotB, string(p)); mu.Unlock() }})
	var wg sync.WaitGroup
	for _, br := range []struct {
		b *notify.Broker
		p string
	}{{a, "a"}, {b, "b"}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 40 {
				br.b.Publish(context.Background(), "t", []byte(fmt.Sprint(br.p, i)))
			}
		}()
	}
	wg.Wait()
	waitFor(t, "both to hear 80", func() bool { mu.Lock(); defer mu.Unlock(); return len(gotA) == 80 && len(gotB) == 80 })
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(gotA, ",") != strings.Join(gotB, ",") {
		t.Fatalf("the instances heard different orders:\nA %v\nB %v", gotA, gotB)
	}
}

func TestALostListenConnectionIsReopenedLoggedAndSignalsAGapAndMessagesFlowAgain(t *testing.T) {
	url, ch := pgURL(t), channelName(t)
	logs := &logBuf{}
	b := newBroker(t, url, ch, notify.Options{Log: logs.logger()})
	pub := notify.New(notify.Options{URL: bites.NewSecret(url), Channel: ch}) // publishes only: never Run, so it holds no LISTEN
	defer pub.Close()
	var gaps atomic.Int32
	got := make(chan string, 4)
	b.Subscribe("t", realtime.Subscriber{Deliver: func(p []byte) { got <- string(p) }, Gap: func() { gaps.Add(1) }})

	ctx := context.Background()
	admin, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	// Only the LISTEN connection of this test has a LISTEN on its channel.
	var killed int
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM (SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE query LIKE 'LISTEN "`+ch+`"%' AND pid <> pg_backend_pid()) k`).Scan(&killed); err != nil || killed != 1 {
		t.Fatalf("killed %d listen connections, err %v", killed, err)
	}
	waitFor(t, "the gap, which comes once the connection is back and listening", func() bool { return gaps.Load() == 1 })
	waitFor(t, "the broker to be ready again", b.Ready)
	if err := pub.Publish(ctx, "t", []byte("after")); err != nil {
		t.Fatal(err)
	}
	select {
	case m := <-got:
		if m != "after" {
			t.Fatalf("heard %q", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("nothing is delivered after the reconnect")
	}
	if !strings.Contains(logs.String(), "the LISTEN connection ended") || !strings.Contains(logs.String(), "retry_in") {
		t.Fatalf("the lost connection was not logged with its retry: %s", logs.String())
	}
}

func TestATopicOnTheBrokerTellsItsSocketsToReloadAfterAGapAndDeliversAcrossInstances(t *testing.T) {
	url, ch := pgURL(t), channelName(t)
	type frame struct {
		Kind string `json:"kind"`
		Text string `json:"text,omitempty"`
	}
	br := [2]*notify.Broker{newBroker(t, url, ch, notify.Options{}), newBroker(t, url, ch, notify.Options{})}
	var topics [2]*realtime.Topics[frame]
	var clients [2]*bitetest.WS
	for i := range topics {
		topics[i] = realtime.NewTopics[frame]("room.", br[i], realtime.TopicsOptions[frame]{GapNotice: func(string) frame { return frame{Kind: "reload"} }})
		app := bites.New(bites.Options{})

		app.Public().WebSocket("/ws", func(_ context.Context, _ struct{}, s *bites.Socket[frame]) (bites.SendOnly, error) {
			return bites.SendOnly{}, topics[i].Subscribe("1", s)
		})
		clients[i] = bitetest.New(t, app).Dial("/ws")
	}
	waitFor(t, "both sockets to join", func() bool { return topics[0].Len("1") == 1 && topics[1].Len("1") == 1 })
	if err := topics[0].Publish("1", frame{Kind: "message", Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range clients {
		if got := c.ReadText(); got != `{"kind":"message","text":"hi"}` {
			t.Fatalf("got %s", got)
		}
	}
	// Instance 1 loses its connection.
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	if _, err := admin.Exec(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE query LIKE 'LISTEN "`+ch+`"%' AND pid <> pg_backend_pid()`); err != nil {
		t.Fatal(err)
	}
	// Both lost theirs (they share the channel): each socket is told to reload, once.
	for _, c := range clients {
		if got := c.ReadText(); got != `{"kind":"reload"}` {
			t.Fatalf("got %s, want the reload notice", got)
		}
	}
}

func TestACloseStopsRunAndPublishAfterItReturnsErrClosed(t *testing.T) {
	url := pgURL(t)
	b := notify.New(notify.Options{URL: bites.NewSecret(url), Channel: channelName(t)})
	ran := make(chan error, 1)
	go func() { ran <- b.Run(context.Background()) }()
	waitFor(t, "listening", b.Ready)
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-ran; err != nil {
		t.Fatalf("Run returned %v after Close", err)
	}
	if b.Ready() {
		t.Fatal("still listening after Close")
	}
	if err := b.Publish(context.Background(), "t", []byte("x")); err != notify.ErrClosed {
		t.Fatalf("Publish returned %v, want ErrClosed", err)
	}
	if err := b.Run(context.Background()); err == nil {
		t.Fatal("a second Run returned nil")
	}
}

func TestAnIdleConnectionSurvivesManyKeepAliveChecksAndStillDelivers(t *testing.T) {
	url, ch := pgURL(t), channelName(t)
	logs := &logBuf{}
	b := newBroker(t, url, ch, notify.Options{KeepAlive: 30 * time.Millisecond, Log: logs.logger()})
	got := make(chan string, 1)
	b.Subscribe("t", realtime.Subscriber{Deliver: func(p []byte) { got <- string(p) }, Gap: func() { t.Error("a keep-alive check signalled a gap") }})
	time.Sleep(400 * time.Millisecond) // more than ten checks
	if err := b.Publish(context.Background(), "t", []byte("still")); err != nil {
		t.Fatal(err)
	}
	select {
	case m := <-got:
		if m != "still" {
			t.Fatalf("heard %q", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("nothing delivered after the keep-alive checks")
	}
	if strings.Contains(logs.String(), "ended") {
		t.Fatalf("the connection was reopened by a keep-alive check: %s", logs.String())
	}
}

func mustConfig(t *testing.T, url string) *pgx.ConnConfig {
	t.Helper()
	c, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestABrokerGivenAConfigListensOnTheDatabaseItNamesNotTheOneItsConnStringNames(t *testing.T) {
	url := pgURL(t)
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { admin.Close(context.Background()) }) // a defer would run before the DROP below
	db := fmt.Sprintf("pgnotify_cfg_%d", os.Getpid())
	admin.Exec(ctx, "DROP DATABASE IF EXISTS "+db)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+db+" WITH (FORCE)"); err != nil {
			t.Errorf("the database of the test is left behind: %v", err)
		}
	})

	cfg := mustConfig(t, url) // ConnString names the admin database
	cfg.Database = db         // set as a test helper does after copying a template
	ch := channelName(t)
	var logs logBuf
	b := notify.New(notify.Options{Config: cfg, Channel: ch, Log: logs.logger(), MinBackoff: 20 * time.Millisecond, MaxBackoff: 100 * time.Millisecond})
	go b.Run(ctx)
	t.Cleanup(func() { b.Close() })
	waitFor(t, "the broker to listen", b.Ready)
	got := make(chan string, 4)
	defer b.Subscribe("room", realtime.Subscriber{Deliver: func(p []byte) { got <- string(p) }})()

	notify := func(c *pgx.ConnConfig, payload string) {
		conn, err := pgx.ConnectConfig(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, "SELECT pg_notify($1, $2)", ch, "room\n"+payload); err != nil {
			t.Fatal(err)
		}
	}
	notify(mustConfig(t, url), "on the admin database")
	notify(cfg, "on the configured database")
	select {
	case p := <-got:
		if p != "on the configured database" {
			t.Fatalf("the broker heard %q: it listens on the database its ConnString names", p)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("nothing was heard on the configured database")
	}
	if !strings.Contains(logs.String(), "database="+db) {
		t.Fatalf("the listening line does not name the database:\n%s", logs.String())
	}
}

func TestTheBrokerKeepsTheContractOfEveryBroker(t *testing.T) {
	url := pgURL(t)
	const name = "conformance.topic"
	bitetest.TestBroker(t, bitetest.BrokerSuite{
		New: func(t *testing.T) (realtime.Broker, realtime.Broker) {
			ch := channelName(t)
			return newBroker(t, url, ch, notify.Options{}), newBroker(t, url, ch, notify.Options{})
		},
		Name:       name,
		Refused:    []string{"", "a\nb", strings.Repeat("n", 256), "bad\xffname"},
		MaxPayload: notify.MaxNotification - len(name) - 1,
		Unstarted: func(t *testing.T) realtime.Broker {
			return notify.New(notify.Options{URL: bites.NewSecret(url), Channel: channelName(t), Log: slog.New(slog.DiscardHandler)})
		},
	})
}

func TestAPublishInATransactionIsHeardWhenItCommitsAndNeverWhenItRollsBack(t *testing.T) {
	url, ch := pgURL(t), channelName(t)
	ctx := context.Background()
	b := newBroker(t, url, ch, notify.Options{})
	got := make(chan string, 10)
	b.Subscribe("orders", realtime.Subscriber{Deliver: func(p []byte) { got <- string(p) }})
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)

	rolled, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.PublishTx(ctx, rolled, "orders", []byte("rolled-back")); err != nil {
		t.Fatal(err)
	}
	if err := rolled.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.PublishTx(ctx, tx, "orders", []byte("committed")); err != nil {
		t.Fatal(err)
	}
	if err := b.PublishTx(ctx, tx, "orders", []byte("committed")); err != nil {
		t.Fatal(err)
	}
	select {
	case p := <-got:
		t.Fatalf("%q was heard before the transaction committed", p)
	case <-time.After(200 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case p := <-got:
		if p != "committed" {
			t.Fatalf("heard %q, want the committed notification", p)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the committed notification never arrived")
	}
	select {
	case p := <-got:
		t.Fatalf("heard %q after the one committed: the rolled-back one, or the identical second one, was sent", p)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestAPublishInATransactionRefusesWhatPublishRefusesBeforeTouchingTheTransaction(t *testing.T) {
	b := notify.New(notify.Options{URL: bites.NewSecret("postgres://nobody@127.0.0.1:1/none")})
	ctx := context.Background()
	if err := b.PublishTx(ctx, nil, "a\nb", nil); err == nil || !strings.Contains(err.Error(), "newline") {
		t.Fatalf("a name with a newline: %v", err)
	}
	var pe *realtime.PayloadError
	if err := b.PublishTx(ctx, nil, "n", bytes.Repeat([]byte("x"), notify.MaxNotification)); !errors.As(err, &pe) {
		t.Fatalf("a notification over the limit: %v, want a *realtime.PayloadError", err)
	}
	if err := b.PublishTx(ctx, nil, "n", []byte("ok")); err == nil || !strings.Contains(err.Error(), "tx is nil") {
		t.Fatalf("a nil tx: %v", err)
	}
	b.Close()
	if err := b.PublishTx(ctx, nil, "n", []byte("ok")); !errors.Is(err, notify.ErrClosed) {
		t.Fatalf("after Close: %v, want ErrClosed", err)
	}
}

func TestAPublishToAPostgresThatCannotBeReachedIsErrBrokerDownAndNotAnEncodingFailure(t *testing.T) {
	b := notify.New(notify.Options{URL: bites.NewSecret("postgres://nobody@127.0.0.1:1/none?connect_timeout=1"), PublishTimeout: 2 * time.Second})
	t.Cleanup(func() { b.Close() })
	err := b.Publish(context.Background(), "n", []byte(`"x"`))
	if err == nil || !errors.Is(err, realtime.ErrBrokerDown) {
		t.Fatalf("a Publish to a database nothing listens on is %v, want an error wrapping realtime.ErrBrokerDown", err)
	}
	var pe *realtime.PayloadError
	if errors.As(err, &pe) || errors.Is(err, realtime.ErrBrokerClosed) {
		t.Fatalf("a Publish that could not connect is %v, which reads as a payload or a closed Broker", err)
	}
}

func TestAClosedBrokerPublishesErrClosedWhichIsErrBrokerClosedAndEndsItsSubscriptionsWithFail(t *testing.T) {
	b := notify.New(notify.Options{URL: bites.NewSecret("postgres://nobody@127.0.0.1:1/none")})
	failed := make(chan error, 2)
	b.Subscribe("room.1", realtime.Subscriber{Deliver: func([]byte) {}, Fail: func(err error) { failed <- err }})
	b.Close()
	select {
	case err := <-failed:
		if !errors.Is(err, notify.ErrClosed) || !errors.Is(err, realtime.ErrBrokerClosed) {
			t.Fatalf("Fail was given %v, want ErrClosed, which is realtime.ErrBrokerClosed", err)
		}
	default:
		t.Fatal("Close ended a subscription without calling its Fail")
	}
	if err := b.Publish(context.Background(), "n", []byte(`"x"`)); !errors.Is(err, notify.ErrClosed) || !errors.Is(err, realtime.ErrBrokerClosed) {
		t.Fatalf("Publish after Close is %v, want ErrClosed wrapping realtime.ErrBrokerClosed", err)
	}
	b.Subscribe("room.2", realtime.Subscriber{Deliver: func([]byte) {}, Fail: func(err error) { failed <- err }})
	select {
	case err := <-failed:
		if !errors.Is(err, realtime.ErrBrokerClosed) {
			t.Fatalf("a Subscribe after Close was told %v", err)
		}
	default:
		t.Fatal("a Subscribe on a closed Broker returned a subscription that is silently dead: Fail was not called")
	}
}

func TestABrokerGivenToManageIsRunByTheAppAndFeedsReadyzWithItsConnection(t *testing.T) {
	url := pgURL(t)
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.Public()
	broker := notify.New(notify.Options{URL: bites.NewSecret(url), Channel: channelName(t), Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.Manage(broker)
	c := bitetest.New(t, app)
	waitFor(t, "the app to run the broker", broker.Ready)
	c.Get("/readyz").Expect(200)
	if c.Get("/livez").Status != 200 {
		t.Fatal("the app is not live")
	}
	// A Broker that never connects: the app serves, and /readyz says it cannot hear.
	app = bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.Public()
	down := notify.New(notify.Options{URL: bites.NewSecret("postgres://nobody@127.0.0.1:1/none?connect_timeout=1"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.Manage(down)
	bitetest.New(t, app).Get("/readyz").Expect(503)
	if down.Ready() {
		t.Fatal("a Broker that never connected is ready")
	}
}

func TestTheBrokerIsAComponentWithRunReadyAndCloseAndNothingElse(t *testing.T) {
	var b any = notify.New(notify.Options{URL: bites.NewSecret("postgres://nobody@127.0.0.1:1/none")})
	if _, ok := b.(bites.Runner); !ok {
		t.Error("the Broker has no Run")
	}
	if r, ok := b.(bites.Readier); !ok || r.Ready() {
		t.Errorf("a Broker that never connected: Readier %v, Ready %v, want the facet and false", ok, ok && r.Ready())
	}
	if _, ok := b.(io.Closer); !ok {
		t.Error("the Broker has no Close")
	}
	if _, ok := b.(interface{ Listening() bool }); ok {
		t.Error("the Broker still has Listening, which Ready replaced")
	}
}

// pgjobsNotifier is modules/pg/jobs.Notifier written out, which pg/notify cannot import: the Broker
// must satisfy it, so a pg/jobs.Options{Notify: broker} compiles. If pg/jobs changes the interface,
// its doc says so and this changes with it.
type pgjobsNotifier interface {
	PublishTx(ctx context.Context, tx interface {
		Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	}, name string, payload []byte) error
	Subscribe(name string, s realtime.Subscriber) (stop func())
}

var _ pgjobsNotifier = (*notify.Broker)(nil)

func TestASubscribeOfANameAcceptsRefusesFailsAtOnceAndRegistersNothing(t *testing.T) {
	b := notify.New(notify.Options{URL: bites.NewSecret("postgres://nobody@127.0.0.1:1/none"), Log: slog.New(slog.DiscardHandler)})
	defer b.Close()
	for name, want := range map[string]string{"": "the name is empty", "a\nb": "newline", strings.Repeat("n", 256): "over 255"} {
		var got []error
		b.Subscribe(name, realtime.Subscriber{Fail: func(err error) { got = append(got, err) }})()
		if len(got) != 1 || !strings.Contains(got[0].Error(), want) {
			t.Errorf("Subscribe(%.20q) called Fail with %v, want one error that says %q", name, got, want)
		}
	}
}

// execFunc is the Pool of a test that decides what a statement does.
type execFunc func() error

func (f execFunc) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, f()
}

func TestAPublishThatLosesItsPoolToACloseIsErrClosedAndNotABrokerThatIsDown(t *testing.T) {
	var b *notify.Broker
	b = notify.New(notify.Options{
		URL:  bites.NewSecret("postgres://nobody@127.0.0.1:1/none"),
		Pool: execFunc(func() error { b.Close(); return errors.New("closed pool") }),
	})
	err := b.Publish(context.Background(), "a", []byte("x"))
	if !errors.Is(err, notify.ErrClosed) || errors.Is(err, realtime.ErrBrokerDown) {
		t.Fatalf("Publish returned %v, want ErrClosed and not ErrBrokerDown", err)
	}
}

func TestACloseThatRacesRunLeavesNoDialAfterItReturned(t *testing.T) {
	for i := range 500 {
		var closed atomic.Bool
		var late atomic.Int32
		cfg, err := pgx.ParseConfig("postgres://nobody@127.0.0.1:1/none?sslmode=disable")
		if err != nil {
			t.Fatal(err)
		}
		cfg.DialFunc = func(context.Context, string, string) (net.Conn, error) {
			if closed.Load() {
				late.Add(1)
			}
			return nil, errors.New("no server in this test")
		}
		b := notify.New(notify.Options{Config: cfg, Log: slog.New(slog.DiscardHandler)})
		ran := make(chan error, 1)
		go func() { ran <- b.Run(context.Background()) }()
		if i%2 == 0 {
			runtime.Gosched()
		}
		b.Close()
		closed.Store(true)
		select {
		case <-ran:
		case <-time.After(5 * time.Second):
			t.Fatal("Run did not return after Close")
		}
		if n := late.Load(); n > 0 {
			t.Fatalf("run %d: the Broker dialed %d times after Close had returned", i, n)
		}
	}
}

// cutter forwards to the test Postgres and, while cutting is on, closes a connection as soon as the
// server has confirmed its LISTEN: the shape of a proxy that does not keep a session.
type cutter struct {
	ln      net.Listener
	cutting atomic.Bool
	mu      sync.Mutex
	conns   []net.Conn
}

func newCutter(t *testing.T) (*cutter, string) {
	t.Helper()
	u, err := url.Parse(pgURL(t))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c, target := &cutter{ln: ln}, u.Host
	t.Cleanup(func() { ln.Close(); c.cut() })
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", target)
			if err != nil {
				in.Close()
				continue
			}
			c.mu.Lock()
			c.conns = append(c.conns, in, out)
			c.mu.Unlock()
			go func() { io.Copy(out, in); out.Close(); in.Close() }()
			go func() {
				buf := make([]byte, 32<<10)
				for {
					n, err := out.Read(buf)
					if n > 0 {
						in.Write(buf[:n])
						if c.cutting.Load() && bytes.Contains(buf[:n], []byte("LISTEN\x00")) {
							break
						}
					}
					if err != nil {
						break
					}
				}
				out.Close()
				in.Close()
			}()
		}
	}()
	u.Host = ln.Addr().String()
	q := u.Query()
	q.Set("sslmode", "disable")
	u.RawQuery = q.Encode()
	return c, u.String()
}

func (c *cutter) cut() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, conn := range c.conns {
		conn.Close()
	}
	c.conns = nil
}

func TestAConnectionThatDiesAsSoonAsItListensIsRetriedWithAGrowingPauseThatStartsOverOnceOneHolds(t *testing.T) {
	proxy, url := newCutter(t)
	proxy.cutting.Store(true)
	logs := &logBuf{}
	b := notify.New(notify.Options{URL: bites.NewSecret(url), Channel: channelName(t), Log: logs.logger(), MinBackoff: 20 * time.Millisecond, MaxBackoff: time.Second})
	go b.Run(context.Background())
	t.Cleanup(func() { b.Close() })
	time.Sleep(1500 * time.Millisecond)
	// 20, 40, 80, 160, 320 and 640 ms are 1.26 s; a pause that starts over each time listens dozens of
	// times. The attempts are counted from the log, since pgx dials once more to cancel on a broken one.
	if n := strings.Count(logs.String(), "pg/notify: listening"); n < 3 || n > 10 {
		t.Fatalf("listened %d times in 1.5s: a connection that does not hold must be retried with a growing pause", n)
	}
	proxy.cutting.Store(false)
	waitFor(t, "a connection that holds", b.Ready)
	time.Sleep(1200 * time.Millisecond) // longer than MaxBackoff
	before := len(logs.String())
	proxy.cut()
	waitFor(t, "the next retry", func() bool { return strings.Contains(logs.String()[before:], "retry_in=") })
	if line := logs.String()[before:]; !strings.Contains(line, "retry_in=2") {
		t.Fatalf("after a connection that held for MaxBackoff the pause did not start over at MinBackoff: %s", line)
	}
}

// listenProxy forwards to the test Postgres, keeps what each client sent first (the startup
// message) and, for the first stall connections that send LISTEN, answers nothing from then on.
type listenProxy struct {
	stall   atomic.Int32
	mu      sync.Mutex
	startup []string
}

func newListenProxy(t *testing.T) (*listenProxy, string) {
	t.Helper()
	u, err := url.Parse(pgURL(t))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p, target := &listenProxy{}, u.Host
	var conns []net.Conn
	t.Cleanup(func() {
		ln.Close()
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, c := range conns {
			c.Close()
		}
	})
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", target)
			if err != nil {
				in.Close()
				continue
			}
			p.mu.Lock()
			conns = append(conns, in, out)
			p.mu.Unlock()
			var silent atomic.Bool
			go func() {
				buf := make([]byte, 32<<10)
				for first := true; ; first = false {
					n, err := in.Read(buf)
					if n > 0 {
						if first {
							p.mu.Lock()
							p.startup = append(p.startup, string(buf[:n]))
							p.mu.Unlock()
						}
						if bytes.Contains(buf[:n], []byte("LISTEN ")) && p.stall.Add(-1) >= 0 {
							silent.Store(true)
						}
						out.Write(buf[:n])
					}
					if err != nil {
						break
					}
				}
				out.Close()
				in.Close()
			}()
			go func() {
				buf := make([]byte, 32<<10)
				for {
					n, err := out.Read(buf)
					if n > 0 && !silent.Load() {
						in.Write(buf[:n])
					}
					if err != nil {
						break
					}
				}
				out.Close()
				in.Close()
			}()
		}
	}()
	u.Host = ln.Addr().String()
	q := u.Query()
	q.Set("sslmode", "disable")
	u.RawQuery = q.Encode()
	return p, u.String()
}

func TestTheListenConnectionTurnsOffTheStatementTimeoutTheURLSets(t *testing.T) {
	proxy, listen := newListenProxy(t)
	u, err := url.Parse(listen)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("statement_timeout", "1234")
	u.RawQuery = q.Encode()
	newBroker(t, u.String(), channelName(t), notify.Options{})
	proxy.mu.Lock()
	defer proxy.mu.Unlock()
	if len(proxy.startup) == 0 || !strings.Contains(proxy.startup[0], "statement_timeout\x000\x00") {
		t.Fatalf("the LISTEN connection started with %q, want statement_timeout 0", proxy.startup)
	}
}

func TestAListenThatIsNeverAnsweredIsGivenUpAfterKeepAliveAndTriedAgain(t *testing.T) {
	proxy, listen := newListenProxy(t)
	proxy.stall.Store(1)
	logs := &logBuf{}
	// The first LISTEN gets no answer: newBroker returns only because a later one did.
	newBroker(t, listen, channelName(t), notify.Options{KeepAlive: 200 * time.Millisecond, Log: logs.logger()})
	if got := logs.String(); !strings.Contains(got, "LISTEN, which is given KeepAlive to answer") {
		t.Fatalf("the log does not say the LISTEN timed out: %s", got)
	}
}

func TestAFamilyWhosePrefixOverlapsAnotherOnTheSameBrokerIsRefused(t *testing.T) {
	b := notify.New(notify.Options{URL: bites.NewSecret("postgres://nobody@127.0.0.1:1/none")})
	defer b.Close()
	realtime.NewTopics[line]("room.lobby.", b, realtime.TopicsOptions[line]{})
	realtime.NewTopics[line]("chat.", b, realtime.TopicsOptions[line]{})
	defer func() {
		r, _ := recover().(*bites.RegistrationError)
		if r == nil || !strings.Contains(r.Error(), `the prefix "room." and the prefix "room.lobby." of another Topics on this Broker`) {
			t.Fatalf("panic %v, want a refusal naming both prefixes", r)
		}
	}()
	realtime.NewTopics[line]("room.", b, realtime.TopicsOptions[line]{})
}

func TestAuthRefusalCallsSubscriberFailAndRefusesLaterSubscribes(t *testing.T) {
	u, err := url.Parse(pgURL(t))
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("postgres", "wrong-password-for-refusal-test")
	logs := &logBuf{}
	b := notify.New(notify.Options{
		URL:        bites.NewSecret(u.String()),
		Log:        logs.logger(),
		MinBackoff: 50 * time.Millisecond,
		MaxBackoff: 200 * time.Millisecond,
	})
	failed := make(chan error, 4)
	stop := b.Subscribe("room.1", realtime.Subscriber{
		Deliver: func([]byte) {},
		Fail:    func(err error) { failed <- err },
	})
	defer stop()
	go b.Run(context.Background())
	t.Cleanup(func() { b.Close() })

	select {
	case err := <-failed:
		if !errors.Is(err, realtime.ErrBrokerDown) {
			t.Fatalf("existing subscriber Fail got %v, want realtime.ErrBrokerDown", err)
		}
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || (pg.Code != "28P01" && pg.Code != "28000") {
			t.Fatalf("Fail error did not carry Postgres auth SQLSTATE: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("Subscriber.Fail was not called on auth refusal; logs:\n%s", logs.String())
	}

	// A subsequent Subscribe while refused fails immediately with ErrBrokerDown.
	laterFailed := make(chan error, 1)
	b.Subscribe("room.2", realtime.Subscriber{
		Deliver: func([]byte) {},
		Fail:    func(err error) { laterFailed <- err },
	})()
	select {
	case err := <-laterFailed:
		if !errors.Is(err, realtime.ErrBrokerDown) {
			t.Fatalf("later Subscribe Fail got %v, want realtime.ErrBrokerDown", err)
		}
	case <-time.After(time.Second):
		t.Fatal("later Subscribe did not fail immediately while refused")
	}
	waitFor(t, "auth refusal logged at Error", func() bool { return strings.Contains(logs.String(), "level=ERROR") })
}
