package pgjobs_test

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nevindra/bites/modules/pgjobs"
	"github.com/nevindra/bites/realtime"
)

// pgNotifier is a pgjobs.Notifier made of LISTEN and pg_notify, so the tests of this module need no
// broker module: one connection of its own for each Subscribe, which is listening when Subscribe
// returns. modules/pgnotify's Broker satisfies the same interface, which its own tests check.
type pgNotifier struct {
	channel string
	cfg     *pgx.ConnConfig
}

var _ pgjobs.Notifier = (*pgNotifier)(nil)

func newNotifier(w *world) *pgNotifier {
	return &pgNotifier{channel: "jobs_" + w.table, cfg: w.pool.Config().ConnConfig}
}

func (n *pgNotifier) PublishTx(ctx context.Context, tx interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}, name string, payload []byte) error {
	_, err := tx.Exec(ctx, "SELECT pg_notify($1, $2)", n.channel, name+"\n"+string(payload))
	return err
}

func (n *pgNotifier) Subscribe(name string, s realtime.Subscriber) func() {
	ctx, cancel := context.WithCancel(context.Background())
	conn, err := pgx.ConnectConfig(ctx, n.cfg.Copy())
	if err == nil {
		_, err = conn.Exec(ctx, "LISTEN "+pgx.Identifier{n.channel}.Sanitize())
	}
	if err != nil {
		cancel()
		if s.Fail != nil {
			s.Fail(err)
		}
		return func() {}
	}
	go func() {
		defer conn.Close(context.WithoutCancel(ctx))
		for {
			note, err := conn.WaitForNotification(ctx)
			if err != nil {
				return
			}
			if rest, ok := strings.CutPrefix(note.Payload, name+"\n"); ok && s.Deliver != nil {
				s.Deliver([]byte(rest))
			}
		}
	}()
	return cancel
}
