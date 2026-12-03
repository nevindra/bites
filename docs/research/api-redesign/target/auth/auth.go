//go:build ignore

package main

import (
	"context"
	"errors"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/password"
	"github.com/nevindra/bites/modules/pg"
)

// Login is what a session keeps: the user it signed in.
type Login struct{ UserID int64 }

// Auth holds what the handlers need; its methods are the handlers and the User Provider.
type Auth struct {
	db        pg.DB
	passwords *password.Hasher
	perEmail  *bites.RateLimiter
}

// User turns a session into its User. T9: it runs only when a session holds a Login, so no
// session is a 401 without code here.
func (a *Auth) User(ctx context.Context, l Login) (User, error) {
	u, err := userByID.One(ctx, a.db, l.UserID)
	if errors.Is(err, pg.ErrNotFound) {
		return User{}, bites.ErrInvalidCredentials
	}
	return u, err
}

// isAdmin lets through administrators and answers 403 to every other signed-in user.
func isAdmin(_ context.Context, _ bites.Request, in struct{ User User }) error {
	if !in.User.IsAdmin {
		return bites.Forbidden("this route is for administrators")
	}
	return nil
}

type Credentials struct {
	Email    Email
	Password Password
}

type SignUp struct {
	Session bites.Session[Login]
	Body    Credentials
}

// SignUp makes an account and signs it in. A taken email is a 409 (the route says so).
// T9: Renew changes the session, and the answer carries its cookie; no Cookies field to fill.
func (a *Auth) SignUp(ctx context.Context, in SignUp) (bites.Created[User], error) {
	hash, err := a.passwords.Hash(ctx, string(in.Body.Password))
	if err != nil {
		return bites.Created[User]{}, err
	}
	acct, err := accounts.Insert(ctx, a.db, Account{Email: in.Body.Email.normal(), PasswordHash: hash})
	if err != nil {
		return bites.Created[User]{}, err
	}
	return bites.Created[User]{Body: acct.User(), Location: "/me"}, in.Session.Renew(ctx, Login{UserID: acct.ID})
}

type LogIn struct {
	Session bites.Session[Login]
	Body    Credentials
}

// errLogIn answers a wrong password and an email with no account alike.
var errLogIn = bites.Unauthorized("the email or the password is wrong")

// LogIn checks the password and starts a new session: 5 tries a minute for each email.
func (a *Auth) LogIn(ctx context.Context, in LogIn) (User, error) {
	email := in.Body.Email.normal()
	if err := a.perEmail.Allow(ctx, email); err != nil {
		return User{}, err
	}
	acct, err := accountByEmail.One(ctx, a.db, email)
	if err != nil && !errors.Is(err, pg.ErrNotFound) {
		return User{}, err
	}
	// T10: an empty hash is checked against a decoy, so a missing account takes as long and is
	// never OK; NewHash is set when the stored parameters are weaker.
	res, err := a.passwords.Check(ctx, string(in.Body.Password), acct.PasswordHash)
	if err != nil {
		return User{}, err
	}
	if !res.OK {
		return User{}, errLogIn
	}
	if res.NewHash != "" {
		if _, err := setPassword.Exec(ctx, a.db, acct.ID, res.NewHash); err != nil {
			bites.Logger(ctx).WarnContext(ctx, "the password hash was not upgraded", "error", err)
		}
	}
	return acct.User(), in.Session.Renew(ctx, Login{UserID: acct.ID})
}

// LogOut ends this session: the store forgets it, so a copy of the cookie opens nothing.
func (a *Auth) LogOut(ctx context.Context, in struct{ Session bites.Session[Login] }) (bites.NoContent, error) {
	return bites.NoContent{}, in.Session.Clear(ctx)
}

// Me answers the signed-in user.
func (a *Auth) Me(_ context.Context, in struct{ User User }) (User, error) { return in.User, nil }

// Stats answers the numbers of the admin page.
func (a *Auth) Stats(ctx context.Context, _ struct{}) (Stats, error) {
	return userStats.One(ctx, a.db)
}
