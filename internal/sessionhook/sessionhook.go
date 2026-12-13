// Package sessionhook is the one door bitetest's Client.ActingAs uses to make the cookie of a session
// without a request (ADR 0027). bites sets Issue when it is imported. It is internal so that no
// application can reach it: bitetest is the only caller, and it needs the Sessions the app
// itself loads, whose keys are what seal the cookie.
package sessionhook

// Issue makes the session cookie that sessions (a *session.Sessions[T]) would give a browser
// after a sign-in that Set value (a T), by the same save the application's handlers cause with
// Session.Set, on the clock of app (a *bites.App). It returns a bites.SetCookie, as any, because
// this package cannot import bites. It is an error when value is not a T, or when the save fails
// (a cookie over 4096 bytes, the Store's error).
var Issue func(app, sessions, value any) (cookie any, err error)
