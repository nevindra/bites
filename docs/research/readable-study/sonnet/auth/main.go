// Command auth serves sign-up, sign-in and an admin route with cookie sessions.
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
var migrationFiles embed.FS

var migrations = migrate.FS("app", migrationFiles, "migrations")

// UserRow is a row of users, with its hash.
type UserRow struct {
	ID           int64 `db:",default"`
	Email        string
	PasswordHash string
	IsAdmin      bool `db:",default"`
}

var (
	users       = pg.NewTable[UserRow]("users")
	userByEmail = pg.NewQuery[UserRow](`SELECT id, email, password_hash, is_admin FROM users WHERE email = $1`)
	userByID    = pg.NewQuery[UserRow](`SELECT id, email, password_hash, is_admin FROM users WHERE id = $1`)
	setHash     = pg.NewStatement(`UPDATE users SET password_hash = $2 WHERE id = $1`)
	countUsers  = pg.NewQuery[int64](`SELECT count(*) FROM users`)
)

// User is what the API says of a user: never the hash.
type User struct {
	ID      int64
	Email   string
	IsAdmin bool
}

func userOf(r UserRow) User { return User{ID: r.ID, Email: r.Email, IsAdmin: r.IsAdmin} }

// Login is what a session holds: the id of the account.
type Login struct {
	UserID int64
}

// SignUp is the input of POST /signup.
type SignUp struct {
	Body struct {
		Email    auth.Email
		Password string `validate:"min=12,max=128"`
	}
	Session bites.Session[Login]
}

// SignIn is the input of POST /login.
type SignIn struct {
	Body struct {
		Email    auth.Email
		Password string `validate:"min=1,max=128"`
	}
	Session bites.Session[Login]
}

// SignOut is the input of POST /logout.
type SignOut struct {
	Session bites.Session[Login]
}

// Me is the input of GET /me.
type Me struct {
	User User
}

// Stats is the answer of GET /admin/stats.
type Stats struct {
	Users int64
}

// Config is what the program is set by.
type Config struct {
	Key     bites.Key
	Origins []string
}

// Service holds what the handlers share.
type Service struct {
	db       pg.DB
	accounts *auth.Accounts[UserRow]
	me       bites.Route[Me]
}

func (s *Service) signUp(ctx context.Context, in SignUp) (bites.Created[User], error) {
	hash, err := s.accounts.Hash(ctx, in.Body.Password)
	if err != nil {
		return bites.Created[User]{}, err
	}
	row, err := users.Insert(ctx, s.db, UserRow{Email: string(in.Body.Email), PasswordHash: hash})
	if err != nil {
		return bites.Created[User]{}, err
	}
	in.Session.Set(Login{UserID: row.ID})
	return bites.Created[User]{Body: userOf(row), Location: s.me.URL(Me{})}, nil
}

func (s *Service) signIn(ctx context.Context, in SignIn) (User, error) {
	row, err := s.accounts.Attempt(ctx, in.Body.Email, in.Body.Password)
	if err != nil {
		return User{}, err
	}
	in.Session.Set(Login{UserID: row.ID})
	return userOf(row), nil
}

func (s *Service) signOut(ctx context.Context, in SignOut) (bites.NoContent, error) {
	in.Session.Clear()
	return bites.NoContent{}, nil
}

func (s *Service) showMe(ctx context.Context, in Me) (User, error) { return in.User, nil }

func (s *Service) stats(ctx context.Context, in struct{}) (Stats, error) {
	n, err := countUsers.One(ctx, s.db)
	return Stats{Users: n}, err
}

func isAdmin(ctx context.Context, u User) error {
	if !u.IsAdmin {
		return bites.Forbidden("this route is for administrators")
	}
	return nil
}

// build adds the routes, the sessions and the middleware to app.
func build(app *bites.App, db *pg.Pool, cfg Config) (sessions *pgsession.Store, rates *pgratelimit.Store) {
	sessions = pgsession.New(db)
	rates = pgratelimit.New(db)

	s := &Service{db: db}
	s.accounts = auth.New(auth.Options[UserRow]{
		Find: func(ctx context.Context, email auth.Email) (UserRow, string, error) {
			row, err := userByEmail.One(ctx, db, string(email))
			return row, row.PasswordHash, err
		},
		SetHash: func(ctx context.Context, a UserRow, hash string) error {
			return setHash.ExecOne(ctx, db, a.ID, hash)
		},
		PerEmail: limit.NewRate(limit.RateOptions{Name: "login", Limit: 5, Period: time.Minute, Store: rates}),
	})

	bites.NewSessions[Login](app, bites.SessionOptions{
		Keys:   []bites.Key{cfg.Key},
		Store:  sessions,
		MaxAge: 30 * 24 * time.Hour,
	})
	app.Provide(func(ctx context.Context, l Login) (User, error) {
		row, err := userByID.One(ctx, db, l.UserID)
		if errors.Is(err, pg.ErrNotFound) {
			return User{}, bites.Unauthorized("the account of this session no longer exists")
		}
		return userOf(row), err
	})

	app.Use(
		// ORIGINS are the web origins whose pages may call the API with the cookie: CORS lets their
		// scripts read the answers, CSRF refuses a state-changing request from any other origin.
		bites.CORS(bites.CORSOptions{
			Origins:     cfg.Origins,
			Credentials: true,
			Methods:     []string{"GET", "POST"},
			Headers:     []string{"Content-Type"},
		}),
		bites.SecurityHeaders(),
		bites.CSRF(bites.CSRFOptions{Origins: cfg.Origins}),
	)

	pub := app.Public()
	pub.Post("/signup", s.signUp, bites.ErrorStatuses(409))
	pub.Post("/login", s.signIn, bites.ErrorStatuses(401, 429))
	pub.OpenAPI("/openapi.json", bites.Info{Title: "auth", Version: "1.0.0"})

	signedIn := app.Require(bites.Authenticated[User]())
	s.me = signedIn.Get("/me", s.showMe)
	app.Require(bites.Authenticated[Login]()).Post("/logout", s.signOut)

	admin := app.Require(bites.Authenticated[User](), bites.Allow(isAdmin))
	admin.Get("/admin/stats", s.stats)
	return sessions, rates
}

// newApp is the whole service.
func newApp(db *pg.Pool, cfg Config) *bites.App {
	app := bites.New()
	sessions, rates := build(app, db, cfg)
	app.Manage(db, migrations, sessions, rates)
	return app
}

func main() {
	addr := os.Getenv("LISTEN")
	if addr == "" {
		addr = ":8080"
	}
	key, err := bites.ParseKey(os.Getenv("SESSION_KEY"))
	if err != nil {
		log.Fatalf("SESSION_KEY: %v", err)
	}
	origins := []string{"http://localhost:3000"}
	if v := os.Getenv("ORIGINS"); v != "" {
		origins = strings.Split(v, ",")
	}
	db := pg.Open(bites.NewSecret(os.Getenv("DATABASE_URL")), pg.Options{})
	app := newApp(db, Config{Key: key, Origins: origins})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.ListenAndServe(ctx, addr); err != nil {
		log.Fatal(err)
	}
}
