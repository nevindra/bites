package main

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"time"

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
	sessions  *bites.Sessions[Login]
	perEmail  *bites.RateLimiter
	log       *slog.Logger
}

func newAuth(d Deps) *Auth {
	return &Auth{
		db:        d.DB,
		passwords: &password.Hasher{},
		sessions: bites.NewSessions[Login](bites.SessionOptions{
			Keys:   [][]byte{d.SessionKey},
			Store:  d.Sessions,
			MaxAge: 30 * 24 * time.Hour,
		}),
		perEmail: bites.NewRateLimiter(bites.RateLimitOptions{Limit: 5, Period: time.Minute, Store: d.EmailLimits, Name: "login-email"}),
		log:      slog.Default(),
	}
}

// User is the Provider of the signed-in User: no session, or a user that is gone, is a 401.
func (a *Auth) User(ctx context.Context, _ bites.Request, deps struct{ Session bites.Session[Login] }) (User, error) {
	if deps.Session.IsNew() {
		return User{}, bites.Unauthorized("sign in first")
	}
	u, err := userByID.One(ctx, a.db, deps.Session.Value.UserID)
	if errors.Is(err, pg.ErrNotFound) {
		return User{}, bites.Unauthorized("sign in first")
	}
	return u, err
}

// signedIn asks for the User, which is the check: the Provider answers 401 without a session.
func signedIn(context.Context, bites.Request, struct{ User User }) error { return nil }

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
func (a *Auth) SignUp(ctx context.Context, in SignUp) (bites.Created[User], error) {
	hash, err := a.passwords.Hash(ctx, string(in.Body.Password))
	if err != nil {
		return bites.Created[User]{}, err
	}
	acct, err := accounts.Insert(ctx, a.db, Account{Email: in.Body.Email.normal(), PasswordHash: hash})
	if err != nil {
		return bites.Created[User]{}, err
	}
	cookie, err := in.Session.Renew(ctx, Login{UserID: acct.ID})
	if err != nil {
		return bites.Created[User]{}, err
	}
	return bites.Created[User]{Body: acct.User(), Location: "/me", Cookies: []bites.Cookie{cookie}}, nil
}

type LogIn struct {
	Session bites.Session[Login]
	Body    Credentials
}

// errLogIn answers a wrong password and an email with no account alike.
var errLogIn = bites.Unauthorized("the email or the password is wrong")

// LogIn checks the password and starts a new session: 5 tries a minute for each email.
func (a *Auth) LogIn(ctx context.Context, in LogIn) (bites.OK[User], error) {
	email := in.Body.Email.normal()
	if err := a.perEmail.Allow(ctx, email); err != nil {
		return bites.OK[User]{}, err
	}
	acct, err := accountByEmail.One(ctx, a.db, email)
	if errors.Is(err, pg.ErrNotFound) {
		// Take as long as a wrong password, so the answer does not say the email has no account.
		if _, err := a.passwords.CheckNone(ctx, string(in.Body.Password)); err != nil {
			return bites.OK[User]{}, err
		}
		return bites.OK[User]{}, errLogIn
	}
	if err != nil {
		return bites.OK[User]{}, err
	}
	res, err := a.passwords.Check(ctx, string(in.Body.Password), acct.PasswordHash)
	if err != nil {
		return bites.OK[User]{}, err
	}
	if !res.OK {
		return bites.OK[User]{}, errLogIn
	}
	if res.Rehash {
		// The right password with weaker stored parameters: store a new hash, and go on if it fails.
		hash, err := a.passwords.Hash(ctx, string(in.Body.Password))
		if err == nil {
			_, err = setPassword.Exec(ctx, a.db, acct.ID, hash)
		}
		if err != nil {
			a.log.WarnContext(ctx, "the password hash was not upgraded", "user", strconv.FormatInt(acct.ID, 10), "error", err)
		}
	}
	cookie, err := in.Session.Renew(ctx, Login{UserID: acct.ID})
	if err != nil {
		return bites.OK[User]{}, err
	}
	return bites.OK[User]{Body: acct.User(), Cookies: []bites.Cookie{cookie}}, nil
}

// LogOut ends this session: the store forgets it, so a copy of the cookie opens nothing.
func (a *Auth) LogOut(ctx context.Context, in struct{ Session bites.Session[Login] }) (bites.NoContent, error) {
	cookie, err := in.Session.Clear(ctx)
	if err != nil {
		return bites.NoContent{}, err
	}
	return bites.NoContent{Cookies: []bites.Cookie{cookie}}, nil
}

// Me answers the signed-in user.
func (a *Auth) Me(_ context.Context, in struct{ User User }) (User, error) { return in.User, nil }

// Stats answers the numbers of the admin page.
func (a *Auth) Stats(ctx context.Context, _ struct{}) (Stats, error) {
	return userStats.One(ctx, a.db)
}
