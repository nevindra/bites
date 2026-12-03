//go:build ignore

package main

import (
	"context"
	"errors"
	"strings"

	"bites.dev/bites"
	"bites.dev/limit"
	"bites.dev/password"
	"bites.dev/pg"
	"bites.dev/sessions"
)

type Auth struct {
	db         *pg.DB
	sessions   *sessions.Manager[Login]
	loginLimit *limit.Limiter
}

type Credentials struct {
	Email    string `json:"email" validate:"email,max=254"`
	Password string `json:"password" validate:"min=12,max=128"`
}

type SignUp struct {
	Session *sessions.Session[Login]
	Body    Credentials
}

func (a *Auth) signup(ctx context.Context, in SignUp) (bites.Created[User], error) {
	hash, err := password.Hash(in.Body.Password)
	if err != nil {
		return bites.Created[User]{}, err
	}
	u, err := insertUser.One(ctx, a.db, strings.ToLower(in.Body.Email), hash)
	if errors.Is(err, pg.ErrUniqueViolation) {
		return bites.Created[User]{}, bites.Conflict("an account with this email already exists")
	}
	if err != nil {
		return bites.Created[User]{}, err
	}
	in.Session.Set(Login{UserID: u.ID}) // a new session id on every Set
	return bites.Created[User]{Body: u}, nil
}

type LogIn struct {
	Session *sessions.Session[Login]
	Body    Credentials
}

func (a *Auth) login(ctx context.Context, in LogIn) (User, error) {
	email := strings.ToLower(in.Body.Email)

	// A *limit.Exceeded answers 429 with Retry-After.
	if err := a.loginLimit.Take(ctx, email); err != nil {
		return User{}, err
	}

	acc, err := findAccount.One(ctx, a.db, email)
	if err != nil && !errors.Is(err, pg.ErrNotFound) {
		return User{}, err
	}

	// An unknown email has an empty hash, which still costs one full check,
	// so the answer takes as long as for a wrong password.
	newHash, err := password.Check(acc.PasswordHash, in.Body.Password)
	if errors.Is(err, password.ErrMismatch) {
		return User{}, bites.Unauthorized("wrong email or password")
	}
	if err != nil {
		return User{}, err
	}
	if newHash != "" {
		if _, err := setPasswordHash.Exec(ctx, a.db, acc.ID, newHash); err != nil {
			return User{}, err
		}
	}

	in.Session.Set(Login{UserID: acc.ID})
	return acc.User, nil
}

func (a *Auth) logout(ctx context.Context, in struct{ Session *sessions.Session[Login] }) (bites.NoContent, error) {
	in.Session.Clear()
	return bites.NoContent{}, nil
}

func (a *Auth) me(ctx context.Context, in struct{ User User }) (User, error) {
	return in.User, nil
}

func (a *Auth) listUsers(ctx context.Context, in struct{}) ([]User, error) {
	return listUsers.All(ctx, a.db)
}

// currentUser is the provider of User: a request whose session holds no
// login is a 401 for every route whose policy asks for a User.
func (a *Auth) currentUser(ctx context.Context, s *sessions.Session[Login]) (User, error) {
	login, ok := s.Get()
	if !ok {
		return User{}, bites.Unauthorized("sign in first")
	}
	u, err := findUser.One(ctx, a.db, login.UserID)
	if errors.Is(err, pg.ErrNotFound) {
		s.Clear()
		return User{}, bites.Unauthorized("the account of this session no longer exists")
	}
	return u, err
}
