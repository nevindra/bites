//go:build ignore

package main

import (
	"context"
	"errors"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/modules/auth"
	"github.com/nevindra/bites/modules/pg"
)

// Login is what a session keeps: the user it signed in.
type Login struct{ UserID int64 }

// Auth holds what the handlers need; its methods are the handlers and the User Provider.
type Auth struct {
	db       pg.DB
	accounts *auth.Accounts[Account]
}

func newAuth(db pg.DB, limits limit.Store) *Auth {
	return &Auth{db: db, accounts: auth.New(auth.Options[Account]{
		Find: func(ctx context.Context, email auth.Email) (Account, string, error) {
			a, err := accountByEmail.One(ctx, db, string(email))
			return a, a.PasswordHash, err
		},
		SetHash: func(ctx context.Context, a Account, hash string) error {
			return setPassword.ExecOne(ctx, db, a.ID, hash)
		},
		PerEmail: limit.NewRate(limit.RateOptions{Name: "login-email", Limit: 5, Period: time.Minute, Store: limits}),
	})}
}

// User is the Provider of User. The sessions provide Login, and a request whose session holds
// none is a 401 before this runs.
func (a *Auth) User(ctx context.Context, l Login) (User, error) {
	u, err := userByID.One(ctx, a.db, l.UserID)
	if errors.Is(err, pg.ErrNotFound) {
		return User{}, bites.Unauthorized("the account of this session no longer exists")
	}
	return u, err
}

// isAdmin lets administrators through and answers 403 to every other signed-in user.
func isAdmin(ctx context.Context, u User) error {
	if !u.IsAdmin {
		return bites.Forbidden("this route is for administrators")
	}
	return nil
}

// Credentials is the body of sign-up and log-in. auth.Email trims, lower-cases and checks the
// address as it is decoded, so both routes store and look up the same form.
type Credentials struct {
	Email    auth.Email
	Password string `validate:"min=12,max=128"`
}

type SignUp struct {
	Session bites.Session[Login]
	Body    Credentials
}

// SignUp makes an account and signs it in; a taken email is a pg.Violation, which the route
// answers 409.
func (a *Auth) SignUp(ctx context.Context, in SignUp) (bites.Created[User], error) {
	hash, err := a.accounts.Hash(ctx, in.Body.Password)
	if err != nil {
		return bites.Created[User]{}, err
	}
	acct, err := accounts.Insert(ctx, a.db, Account{Email: string(in.Body.Email), PasswordHash: hash})
	if err != nil {
		return bites.Created[User]{}, err
	}
	in.Session.Set(Login{UserID: acct.ID}) // a new session id; the answer carries its cookie
	return bites.Created[User]{Body: acct.User(), Location: "/me"}, nil
}

type LogIn struct {
	Session bites.Session[Login]
	Body    Credentials
}

// LogIn checks the password (5 tries a minute per email, the same 401 for a wrong password and
// an unknown email, a stronger hash stored when the old one is weak) and starts a new session.
func (a *Auth) LogIn(ctx context.Context, in LogIn) (User, error) {
	acct, err := a.accounts.Attempt(ctx, in.Body.Email, in.Body.Password)
	if err != nil {
		return User{}, err
	}
	in.Session.Set(Login{UserID: acct.ID})
	return acct.User(), nil
}

// LogOut ends this session: the store forgets it, so a copy of the cookie opens nothing.
func (a *Auth) LogOut(ctx context.Context, in struct{ Session bites.Session[Login] }) (bites.NoContent, error) {
	in.Session.Clear()
	return bites.NoContent{}, nil
}

func (a *Auth) Me(ctx context.Context, in struct{ User User }) (User, error) { return in.User, nil }

func (a *Auth) Stats(ctx context.Context, _ struct{}) (Stats, error) {
	return userStats.One(ctx, a.db)
}
