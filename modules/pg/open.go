package pg

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nevindra/bites"
)

// Options are the limits of the pool Open makes, and what it reports of the statements it runs. The zero Options is the safe default: a connect
// timeout, a statement timeout and an idle-in-transaction timeout, so a database that does not
// answer, a statement that runs away and a transaction left open each end. A setting the URL gives
// (statement_timeout=..., connect_timeout=..., pool_max_conns=...) is kept where its Option is
// zero; an Option that is set wins over the URL.
type Options struct {
	// MaxConns is the most connections the pool opens; 0 is pgxpool's default, the larger of 4 and
	// the number of CPUs.
	MaxConns int32
	// ConnectTimeout bounds opening one connection; 0 is 5 seconds.
	ConnectTimeout time.Duration
	// StatementTimeout is the server's statement_timeout for every connection; 0 is 30 seconds, a
	// negative value none.
	StatementTimeout time.Duration
	// IdleInTransactionTimeout is the server's idle_in_transaction_session_timeout, which ends a
	// session whose transaction waits on the application; 0 is 60 seconds, a negative value none.
	IdleInTransactionTimeout time.Duration
	// SlowQuery is how long a statement may take before Open's pool logs it at Warn, with its
	// declaration, duration, row count and number of arguments, never the arguments; 0 is 500
	// milliseconds, a negative value none. Open refuses it set together with Observer.
	SlowQuery time.Duration
	// Log is the logger the lines of the pool go to. Nil sends the slow statements to the logger of
	// the request (bites.Logger of the statement's context) and writes nothing else. A logger given
	// here also receives every statement as a Debug line, which its handler shows or drops, since
	// asking the logger of the request whether Debug is on would cost an allocation for each
	// statement.
	Log *slog.Logger
	// Observer is told of every statement the pool runs, and replaces the logging of SlowQuery and
	// Log: for metrics or a log of your own (ADR 0099). Nil logs as above. Setting it together with
	// Log or SlowQuery is refused by Open, since they would be ignored.
	Observer Observer
}

// Open makes a pool for url (postgres://user:pass@host:5432/db?sslmode=...) with the limits of
// opts. It does not connect: the first statement does, so a database that is down at start is an
// error of the first request and not a refused start, which a rolling restart during a database
// blip would turn into an outage. pg.Check, called in main, is where a start waits for the
// database. Statements are reported to the log or the Observer of opts (see Options.SlowQuery). Give the pool to the app with app.Service(pg.Service(pool)) so it closes at Shutdown.
func Open(ctx context.Context, url string, opts Options) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("pg.Open: %w", err)
	}
	if opts.MaxConns > 0 {
		cfg.MaxConns = opts.MaxConns
	}
	if opts.ConnectTimeout > 0 || cfg.ConnConfig.ConnectTimeout == 0 {
		cfg.ConnConfig.ConnectTimeout = durationOr(opts.ConnectTimeout, 5*time.Second)
	}
	setParam(cfg, "statement_timeout", opts.StatementTimeout, 30*time.Second)
	setParam(cfg, "idle_in_transaction_session_timeout", opts.IdleInTransactionTimeout, 60*time.Second)
	if opts.Observer != nil && (opts.Log != nil || opts.SlowQuery != 0) {
		return nil, fmt.Errorf("pg.Open: Options.Observer replaces the logging, so Options.Log and Options.SlowQuery would be ignored: set the Observer alone, or Log and SlowQuery without it")
	}
	obs := opts.Observer
	if obs == nil && (opts.SlowQuery >= 0 || opts.Log != nil) {
		slow := opts.SlowQuery
		if slow == 0 {
			slow = 500 * time.Millisecond
		}
		obs = logObserver(opts.Log, slow)
	}
	if obs != nil {
		cfg.ConnConfig.Tracer = &tracer{fn: obs}
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("pg.Open: %w", err)
	}
	return pool, nil
}

func durationOr(d, def time.Duration) time.Duration {
	if d == 0 {
		return def
	}
	return d
}

// setParam sets a server setting in milliseconds: the Option when set (negative: 0, which is
// none), else the URL's, else the default.
func setParam(cfg *pgxpool.Config, name string, opt, def time.Duration) {
	p := cfg.ConnConfig.RuntimeParams
	_, inURL := p[name]
	switch {
	case opt < 0:
		p[name] = "0"
	case opt > 0:
		p[name] = strconv.FormatInt(opt.Milliseconds(), 10)
	case !inURL:
		p[name] = strconv.FormatInt(def.Milliseconds(), 10)
	}
}

// Service is the pool as a bites.Service, named pg/<database>: nothing to start, and Stop closes
// the pool once the app has drained, so a statement still running at Shutdown finishes.
func Service(pool *pgxpool.Pool) bites.Service {
	name := "pg"
	if pool != nil {
		db := strings.Map(func(r rune) rune {
			if r <= ' ' || r == '"' || r == '\'' || r == 0x7f {
				return '_'
			}
			return r
		}, pool.Config().ConnConfig.Database)
		if db != "" {
			name += "/" + db
		}
	}
	return bites.Service{Name: name, Stop: func(context.Context) error {
		if pool != nil {
			pool.Close()
		}
		return nil
	}}
}
