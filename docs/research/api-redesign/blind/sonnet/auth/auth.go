//go:build ignore

package main

import (
	"context"
	"errors"
	"fmt"

	"bites.dev/bites"
	"bites.dev/bites/limit"
	"bites.dev/bites/password"
	"bites.dev/bites/pg"
	"bites.dev/bites/session"
)

// Login is what the session cookie's server-side record holds.
type Login struct{ UserID int64 }

// User is the signed-in account, provided per request to any handler or
// policy that asks for it.
type User struct {
	ID      int64
	Email   string
	IsAdmin bool
}

type Auth struct {
	db      *pg.DB
	limiter *limit.Limiter
}

// currentUser is a Provider: it depends on the session, and it is run only
// for routes whose Input or policy asks for a User.
func (a *Auth) currentUser(ctx context.Context, s session.Session[Login]) (User, error) {
	login, ok := s.Get()
	if !ok {
		return User{}, bites.Unauthorized("sign in first")
	}
	acc, err := accountByID.One(ctx, a.db, login.UserID)
	if errors.Is(err, pg.ErrNoRows) {
		return User{}, bites.Unauthorized("sign in first")
	}
	return User{ID: acc.ID, Email: acc.Email, IsAdmin: acc.IsAdmin}, err
}

func isAdmin(ctx context.Context, u User) error {
	if !u.IsAdmin {
		return bites.Forbidden("%s is not an admin", u.Email)
	}
	return nil
}

type Credentials struct {
	Email    bites.Email // trimmed and lower-cased when decoded
	Password string      `validate:"min=8,max=72"`
}

type SignUp struct {
	Session session.Session[Login]
	Body    Credentials
}

type Me struct {
	ID      int64
	Email   string
	IsAdmin bool
}

func me(u User) Me { return Me{ID: u.ID, Email: u.Email, IsAdmin: u.IsAdmin} }

func (a *Auth) signUp(ctx context.Context, in SignUp) (bites.Created[Me], error) {
	hash, err := password.Hash(in.Body.Password)
	if err != nil {
		return bites.Created[Me]{}, err
	}
	acc, err := insertAccount.One(ctx, a.db, in.Body.Email, hash)
	if errors.Is(err, pg.ErrUnique) {
		return bites.Created[Me]{}, bites.Conflict("%s is already registered", in.Body.Email)
	}
	if err != nil {
		return bites.Created[Me]{}, err
	}
	in.Session.Start(Login{UserID: acc.ID}) // new session id: no fixation
	return bites.Created[Me]{
		Body:     me(User{ID: acc.ID, Email: acc.Email}),
		Location: "/me",
	}, nil
}

type LogIn struct {
	Session session.Session[Login]
	Body    Credentials
}

func (a *Auth) logIn(ctx context.Context, in LogIn) (Me, error) {
	if err := a.limiter.Allow(ctx, string(in.Body.Email)); err != nil {
		return Me{}, err // 429 with Retry-After
	}
	acc, err := accountByEmail.One(ctx, a.db, in.Body.Email)
	if err != nil && !errors.Is(err, pg.ErrNoRows) {
		return Me{}, err
	}
	// An unknown email has an empty hash: Check still spends the same time.
	ok, newHash, err := password.Check(acc.PasswordHash, in.Body.Password)
	if err != nil {
		return Me{}, err
	}
	if !ok {
		return Me{}, bites.Unauthorized("wrong email or password")
	}
	if newHash != "" { // the hash used old parameters: store the stronger one
		if _, err := rehash.Run(ctx, a.db, acc.ID, newHash); err != nil {
			return Me{}, fmt.Errorf("rehash: %w", err)
		}
	}
	in.Session.Start(Login{UserID: acc.ID})
	return me(User{ID: acc.ID, Email: acc.Email, IsAdmin: acc.IsAdmin}), nil
}

type LogOut struct {
	Session session.Session[Login]
}

func (a *Auth) logOut(ctx context.Context, in LogOut) (bites.None, error) {
	in.Session.End()
	return bites.None{}, nil
}

type WhoAmI struct{ User User }

func (a *Auth) whoAmI(ctx context.Context, in WhoAmI) (Me, error) { return me(in.User), nil }

func (a *Auth) listUsers(ctx context.Context, _ bites.None) ([]Me, error) {
	rows, err := allAccounts.All(ctx, a.db)
	out := make([]Me, len(rows))
	for i, r := range rows {
		out[i] = Me{ID: r.ID, Email: r.Email, IsAdmin: r.IsAdmin}
	}
	return out, err
}
