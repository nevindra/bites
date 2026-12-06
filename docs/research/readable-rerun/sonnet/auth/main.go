package main

import (
	"context"
	"embed"
	"errors"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/auth"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pgratelimit"
	"github.com/nevindra/bites/modules/pgsession"
)

//go:embed migrations/*.sql
var migrations embed.FS

// User is what the API answers: never the hash.
type User struct {
	ID      int64
	Email   string
	IsAdmin bool
}

// userRow is the users table.
type userRow struct {
	ID           int64 `db:",default"`
	Email        string
	PasswordHash string
	IsAdmin      bool `db:",default"`
}

func (r userRow) user() User { return User{ID: r.ID, Email: r.Email, IsAdmin: r.IsAdmin} }

var users = pg.NewTable[userRow]("users")

var userByID = pg.NewQuery[userRow](`SELECT id, email, password_hash, is_admin FROM users WHERE id = $1`)
var userByEmail = pg.NewQuery[userRow](`SELECT id, email, password_hash, is_admin FROM users WHERE email = $1`)
var setHash = pg.NewStatement(`UPDATE users SET password_hash = $2 WHERE id = $1`)
var countUsers = pg.NewQuery[int64](`SELECT count(*) FROM users`)

// Login is what a session holds.
type Login struct {
	UserID int64
}

type Credentials struct {
	Body struct {
		Email    auth.Email
		Password string `validate:"min=12,max=128"`
	}
	Session bites.Session[Login]
}

type LogoutIn struct {
	Session bites.Session[Login]
}

type MeIn struct {
	User User
}

type Stats struct {
	Users int64
}

type stores struct {
	sessions *pgsession.Store
	limits   *pgratelimit.Store
}

func newStores(db pg.DB) stores {
	return stores{sessions: pgsession.New(db), limits: pgratelimit.New(db)}
}

// components are what the app manages after the pool, in start order.
func (s stores) components() []any {
	return []any{migrate.FS("app", migrations, "migrations"), s.sessions, s.limits}
}

func (s stores) sets() []migrate.Set {
	return []migrate.Set{migrate.FS("app", migrations, "migrations"), s.sessions.Migrations(), s.limits.Migrations()}
}

type service struct {
	db       pg.DB
	accounts *auth.Accounts[User]
	me       bites.Route[MeIn]
}

func (s *service) signup(ctx context.Context, in Credentials) (bites.Created[User], error) {
	hash, err := s.accounts.Hash(ctx, in.Body.Password)
	if err != nil {
		return bites.Created[User]{}, err
	}
	row, err := users.Insert(ctx, s.db, userRow{Email: string(in.Body.Email), PasswordHash: hash})
	if err != nil {
		return bites.Created[User]{}, err
	}
	in.Session.Set(Login{UserID: row.ID})
	return bites.Created[User]{Body: row.user(), Location: s.me.URL(MeIn{})}, nil
}

func (s *service) login(ctx context.Context, in Credentials) (User, error) {
	u, err := s.accounts.Attempt(ctx, in.Body.Email, in.Body.Password)
	if err != nil {
		return User{}, err
	}
	in.Session.Set(Login{UserID: u.ID})
	return u, nil
}

func (s *service) logout(ctx context.Context, in LogoutIn) (bites.NoContent, error) {
	in.Session.Clear()
	return bites.NoContent{}, nil
}

func (s *service) whoAmI(ctx context.Context, in MeIn) (User, error) {
	return in.User, nil
}

func (s *service) stats(ctx context.Context, in struct{}) (Stats, error) {
	n, err := countUsers.One(ctx, s.db)
	return Stats{Users: n}, err
}

func newApp(db pg.DB, st stores, key bites.Key, origins []string) *bites.App {
	app := bites.New(bites.Options{WebSocketOrigins: origins})
	app.Use(
		bites.SecurityHeaders(),
		bites.CORS(bites.CORSOptions{Origins: origins, Credentials: true, Headers: []string{"Content-Type"}, Methods: []string{"GET", "POST"}}),
		bites.CSRF(bites.CSRFOptions{Origins: origins}),
	)
	bites.NewSessions[Login](app, bites.SessionOptions{
		Keys:   []bites.Key{key},
		MaxAge: 30 * 24 * time.Hour,
		Store:  st.sessions,
	})
	app.Provide(func(ctx context.Context, l Login) (User, error) {
		row, err := userByID.One(ctx, db, l.UserID)
		if errors.Is(err, pg.ErrNotFound) {
			return User{}, bites.Unauthorized("the account of this session no longer exists")
		}
		return row.user(), err
	})

	s := &service{db: db}
	s.accounts = auth.New(auth.Options[User]{
		Find: func(ctx context.Context, email auth.Email) (User, string, error) {
			row, err := userByEmail.One(ctx, db, string(email))
			return row.user(), row.PasswordHash, err
		},
		SetHash: func(ctx context.Context, u User, hash string) error {
			return setHash.ExecOne(ctx, db, u.ID, hash)
		},
		PerEmail: limit.NewRate(limit.RateOptions{Name: "login-email", Limit: 5, Period: time.Minute, Store: st.limits}),
	})

	public := app.Public()
	public.Post("/signup", s.signup, bites.ErrorStatuses(409))
	public.Post("/login", s.login, bites.ErrorStatuses(401, 429))
	public.OpenAPI("/openapi.json", bites.Info{Title: "auth", Version: "1"})

	session := app.Require(bites.Authenticated[Login]())
	session.Post("/logout", s.logout)

	signedIn := app.Require(bites.Authenticated[User]())
	s.me = signedIn.Get("/me", s.whoAmI)

	admins := app.Require(bites.Authenticated[User](), bites.Allow(func(ctx context.Context, d struct{ User User }) error {
		if !d.User.IsAdmin {
			return bites.Forbidden("this route is for administrators")
		}
		return nil
	}))
	admins.Get("/admin/stats", s.stats)
	return app
}

func main() {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		log.Fatal("DATABASE_URL is not set")
	}
	key, err := bites.ParseKey(os.Getenv("SESSION_KEY"))
	if err != nil {
		log.Fatalf("SESSION_KEY: %v", err)
	}
	origins := []string{"http://localhost:3000"}
	if v := os.Getenv("ORIGINS"); v != "" {
		origins = nil
		for _, o := range strings.Split(v, ",") {
			origins = append(origins, strings.TrimSpace(o))
		}
	}
	addr := os.Getenv("LISTEN")
	if addr == "" {
		addr = ":8080"
	}
	db := pg.Open(bites.NewSecret(url), pg.Options{})
	st := newStores(db)
	app := newApp(db, st, key, origins)
	app.Manage(append([]any{db}, st.components()...)...)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.ListenAndServe(ctx, addr); err != nil {
		log.Fatal(err)
	}
}
