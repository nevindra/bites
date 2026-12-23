# password-reset

The rule of the application that `bites new -auth` writes: once a password reset committed, nothing made with the old password lets a request in ([ADR 0104](../../docs/adr/0104-bites-new-auth-writes-sign-in-and-a-password-reset-as-the-applications-own-code.md)). It is kept by three transactions of one account: a sign-in, the making of an API token, and the reset.

- `SessionChecksEpoch`: the `SessionLogin` Provider refuses a session whose epoch is not the account's.
- `ResetBumpsEpoch`: the reset adds one to `auth_epoch` in the statement that writes the password.
- `TokenLocksUser`: `CreateToken` reads the epoch `FOR SHARE`, which waits for a reset and holds one off.
- `TokenChecksEpoch`: `CreateToken` refuses a session of an epoch that has passed.

The conformance test writes an application with `bites new -auth`, puts `testdata/drive_test.go` in it and runs it there: the driver holds each request after the statement that ends a step of the model, with an observer of its own pool, and records the rows after each step. It needs `BITES_PG_URL`.

Last verified against the code: aed84e0 (2026-12-23)

Sources: `cmd/bites/templates/auth.go.tmpl` (Auth.SessionLogin, Auth.SignIn, Auth.ConfirmReset), `cmd/bites/templates/tokens.go.tmpl` (Auth.CreateToken, signedIn)
