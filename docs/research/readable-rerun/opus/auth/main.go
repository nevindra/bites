// Command auth signs people up and in with an email and a password, keeps
// them signed in with a cookie session, and shows an administrator a count.
package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"net/mail"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/password"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pgratelimit"
	"github.com/nevindra/bites/modules/pgsession"
)

//go:embed migrations/*.sql
var migrations embed.FS

// sessionLifetime is how long a session lasts.
const sessionLifetime = 30 * 24 * time.Hour

// User is a user as answered: never the password or its hash.
type User struct {
	ID      int64
	Email   string
	IsAdmin bool
}

type userRow struct {
	ID           int64
	Email        string
	PasswordHash string
	IsAdmin      bool
}

// Login is what a session holds.
type Login struct {
	UserID int64
}

// Stats is what GET /admin/stats answers.
type Stats struct {
	Users int64
}

var (
	insertUser  = pg.NewQuery[User](`INSERT INTO users (email, password_hash) VALUES ($1, $2) RETURNING id, email, is_admin`)
	userByEmail = pg.NewQuery[userRow](`SELECT id, email, password_hash, is_admin FROM users WHERE email = $1`)
	userByID    = pg.NewQuery[User](`SELECT id, email, is_admin FROM users WHERE id = $1`)
	setHash     = pg.NewStatement(`UPDATE users SET password_hash = $2 WHERE id = $1`)
	countUsers  = pg.NewQuery[int64](`SELECT count(*) FROM users`)
)

// normalizeEmail trims and lower-cases the email field p points to, and
// checks that it is an address.
func normalizeEmail(p *string) error {
	*p = strings.ToLower(strings.TrimSpace(*p))
	a, err := mail.ParseAddress(*p)
	if err != nil || a.Address != *p {
		return bites.Invalid(p, "must be an email address")
	}
	return nil
}

// SignUp is the Input of POST /signup.
type SignUp struct {
	Body struct {
		Email    string `validate:"max=320" example:"ada@example.com"`
		Password string `validate:"min=12,max=128"`
	}
	Session bites.Session[Login]
}

// Validate trims, lower-cases and checks the email.
func (in *SignUp) Validate() error { return normalizeEmail(&in.Body.Email) }

// LogIn is the Input of POST /login.
type LogIn struct {
	Body struct {
		Email    string `validate:"max=320" example:"ada@example.com"`
		Password string `validate:"min=1,max=128"`
	}
	Session bites.Session[Login]
}

// Validate trims, lower-cases and checks the email.
func (in *LogIn) Validate() error { return normalizeEmail(&in.Body.Email) }

// LogOut is the Input of POST /logout.
type LogOut struct {
	Session bites.Session[Login]
}

// Me is the Input of GET /me.
type Me struct {
	Me User
}

// Config is what the app is built from.
type Config struct {
	// Pool is the database. Nil builds the app with no database: sessions in the cookie and the
	// login limit in memory, for a test that only checks the app registers.
	Pool       *pg.Pool
	SessionKey bites.Key
	Origins    []string
	Clock      bites.Clock
}

type accounts struct {
	db        pg.DB
	passwords *password.Hasher
	logins    *limit.Rate
}

func (a *accounts) signup(ctx context.Context, in SignUp) (bites.Created[User], error) {
	hash, err := a.passwords.Hash(ctx, in.Body.Password)
	if err != nil {
		return bites.Created[User]{}, err
	}
	u, err := insertUser.One(ctx, a.db, in.Body.Email, hash)
	var ce *pg.ConstraintError
	if errors.As(err, &ce) && ce.Kind == pg.KindUnique {
		return bites.Created[User]{}, bites.Conflict("this email is already in use")
	}
	if err != nil {
		return bites.Created[User]{}, err
	}
	in.Session.Set(Login{UserID: u.ID})
	return bites.Created[User]{Body: u, Location: "/me"}, nil
}

func (a *accounts) login(ctx context.Context, in LogIn) (User, error) {
	if err := a.logins.Allow(ctx, in.Body.Email); err != nil {
		return User{}, err // a 429 on the sixth attempt in a minute
	}
	row, err := userByEmail.One(ctx, a.db, in.Body.Email)
	if err != nil && !errors.Is(err, pg.ErrNotFound) {
		return User{}, err
	}
	// an unknown email is checked against "" and costs the same as a wrong password
	res, err := a.passwords.Check(ctx, in.Body.Password, row.PasswordHash)
	if err != nil {
		return User{}, err
	}
	if !res.OK {
		return User{}, bites.Unauthorized("the email or the password is wrong")
	}
	if res.NewHash != "" {
		if err := setHash.ExecOne(ctx, a.db, row.ID, res.NewHash); err != nil {
			return User{}, err
		}
	}
	in.Session.Set(Login{UserID: row.ID})
	return User{ID: row.ID, Email: row.Email, IsAdmin: row.IsAdmin}, nil
}

func (a *accounts) logout(ctx context.Context, in LogOut) (bites.NoContent, error) {
	in.Session.Clear()
	return bites.NoContent{}, nil
}

func (a *accounts) me(ctx context.Context, in Me) (User, error) {
	return in.Me, nil
}

func (a *accounts) stats(ctx context.Context, in struct{}) (Stats, error) {
	n, err := countUsers.One(ctx, a.db)
	return Stats{Users: n}, err
}

func onlyAdmins(ctx context.Context, u User) error {
	if !u.IsAdmin {
		return bites.Forbidden("this route is for administrators")
	}
	return nil
}

// newApp builds the service.
func newApp(cfg Config) *bites.App {
	app := bites.New(bites.Options{Clock: cfg.Clock})
	app.Use(
		bites.SecurityHeaders(),
		bites.CORS(bites.CORSOptions{Origins: cfg.Origins, Credentials: true, Methods: []string{"GET", "POST"}, Headers: []string{"Content-Type"}}),
		bites.CSRF(bites.CSRFOptions{Origins: cfg.Origins}),
	)

	a := &accounts{passwords: &password.Hasher{}}
	so := bites.SessionOptions{Keys: []bites.Key{cfg.SessionKey}, MaxAge: sessionLifetime}
	rate := limit.RateOptions{Name: "login", Limit: 5, Period: time.Minute}
	if cfg.Pool != nil {
		a.db = cfg.Pool
		sessions := pgsession.New(cfg.Pool)
		buckets := pgratelimit.New(cfg.Pool)
		so.Store = sessions  // logout forgets the session on the server
		rate.Store = buckets // the limit holds across every instance
		app.Manage(cfg.Pool, migrate.FS("auth", migrations, "migrations"), sessions, buckets)
	}
	a.logins = limit.NewRate(rate)
	bites.NewSessions[Login](app, so)

	app.Provide(func(ctx context.Context, l Login) (User, error) {
		u, err := userByID.One(ctx, a.db, l.UserID)
		if errors.Is(err, pg.ErrNotFound) {
			return User{}, bites.Unauthorized("the account of this session no longer exists")
		}
		return u, err
	})

	public := app.Public()
	public.Post("/signup", a.signup, bites.ErrorStatuses(409))
	public.Post("/login", a.login, bites.ErrorStatuses(401, 429))
	public.OpenAPI("/openapi.json", bites.Info{Title: "auth", Version: "1.0.0"})

	signedIn := app.Require(bites.Authenticated[User]())
	signedIn.Post("/logout", a.logout)
	signedIn.Get("/me", a.me)

	admins := app.Require(bites.Allow(onlyAdmins))
	admins.Get("/admin/stats", a.stats)
	return app
}

func main() {
	if err := run(); err != nil {
		slog.Error("auth stopped", "err", err)
		os.Exit(1)
	}
}

func run() error {
	key, err := bites.ParseKey(os.Getenv("SESSION_KEY"))
	if err != nil {
		return fmt.Errorf("SESSION_KEY: %w", err)
	}
	origins := []string{"http://localhost:3000"}
	if v := os.Getenv("ORIGINS"); v != "" {
		origins = strings.Split(v, ",")
		for i := range origins {
			origins[i] = strings.TrimSpace(origins[i])
		}
	}
	addr := os.Getenv("LISTEN")
	if addr == "" {
		addr = ":8080"
	}
	pool := pg.Open(bites.NewSecret(os.Getenv("DATABASE_URL")), pg.Options{})
	app := newApp(Config{Pool: pool, SessionKey: key, Origins: origins})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return app.ListenAndServe(ctx, addr)
}
