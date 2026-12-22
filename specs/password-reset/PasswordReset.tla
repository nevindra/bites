---- MODULE PasswordReset ----
\* A password reset beside the two requests that can carry the old password past it, on one
\* account of an application written by bites new -auth (ADR 0104). The sign-in S has the old
\* password. The request C makes an API token on a session signed in before the reset. The reset R
\* is one transaction: it locks the account's row (RLock), then writes the password, adds one to
\* auth_epoch, deletes the tokens and the sessions and commits (RCommit, one step: at READ
\* COMMITTED nobody sees any of it before the commit). A session that S saves between the delete
\* and the commit survives, as one saved after the commit does, so the model has the second alone.
\*
\* The promises, once the reset committed:
\*   NoOldSessionAfterReset   no session signed in with the old password lets a request in
\*   NoOldTokenAfterReset     no token made with the old password is left
EXTENDS Naturals

CONSTANTS
  \* Plants: each is TRUE in the code, and FALSE brings back the bug its guard keeps out.
  SessionChecksEpoch,  \* the SessionLogin Provider compares the session's epoch with the row's
  ResetBumpsEpoch,     \* the reset adds one to auth_epoch as it writes the password
  TokenLocksUser,      \* CreateToken reads the epoch FOR SHARE, so it waits for a reset
  TokenChecksEpoch     \* CreateToken refuses when the epoch it read is not the session's

VARIABLES
  epoch,        \* users.auth_epoch, as committed
  old,          \* the store holds the session from before the reset
  late,         \* the store holds the session that S saved
  token,        \* the account has an API token
  spc,          \* S: start, found (the account is read), signed or refused
  sstale,       \* S read the hash of the new password
  cpc,          \* C: start, authed, checked (it read the epoch in its transaction), made or refused
  seen,         \* the epoch C read there
  rpc           \* R: start, locked or done

vars == <<epoch, old, late, token, spc, sstale, cpc, seen, rpc>>

Init ==
  /\ epoch = 0
  /\ old = TRUE
  /\ late = FALSE
  /\ token = FALSE
  /\ spc = "start"
  /\ sstale = FALSE
  /\ cpc = "start"
  /\ seen = 0
  /\ rpc = "start"

\* Whether the Provider lets in a session of the old password, whose epoch is 0.
Accepted == ~SessionChecksEpoch \/ epoch = 0

\* The reset holds the row: FOR UPDATE until it commits.
Locked == rpc = "locked"

\* Accounts.Attempt: Find reads the hash and the epoch in one row.
SFind ==
  /\ spc = "start"
  /\ spc' = "found"
  /\ sstale' = (rpc = "done")
  /\ UNCHANGED <<epoch, old, late, token, cpc, seen, rpc>>

\* argon2 compares the password with the hash Find read, and the handler returned: the session is
\* saved with the epoch Find read.
SSave ==
  /\ spc = "found"
  /\ spc' = IF sstale THEN "refused" ELSE "signed"
  /\ late' = (late \/ ~sstale)
  /\ UNCHANGED <<epoch, old, token, sstale, cpc, seen, rpc>>

\* The policy of POST /auth/tokens runs the Provider of SessionLogin.
CAuth ==
  /\ cpc = "start"
  /\ cpc' = IF old /\ Accepted THEN "authed" ELSE "refused"
  /\ UNCHANGED <<epoch, old, late, token, spc, sstale, seen, rpc>>

\* CreateToken reads the epoch in its transaction. FOR SHARE waits while the reset holds the row.
CCheck ==
  /\ cpc = "authed"
  /\ TokenLocksUser => ~Locked
  /\ cpc' = "checked"
  /\ seen' = epoch
  /\ UNCHANGED <<epoch, old, late, token, spc, sstale, rpc>>

\* It refuses an epoch that is not the session's, 0, or inserts and commits. The foreign key of the
\* insert waits for a row locked FOR UPDATE.
CInsert ==
  /\ cpc = "checked"
  /\ IF TokenChecksEpoch /\ seen # 0
       THEN /\ cpc' = "refused"
            /\ UNCHANGED token
       ELSE /\ ~Locked
            /\ cpc' = "made"
            /\ token' = TRUE
  /\ UNCHANGED <<epoch, old, late, spc, sstale, seen, rpc>>

\* The reset's SELECT FOR UPDATE, which waits while CreateToken holds the row FOR SHARE.
RLock ==
  /\ rpc = "start"
  /\ TokenLocksUser => cpc # "checked"
  /\ rpc' = "locked"
  /\ UNCHANGED <<epoch, old, late, token, spc, sstale, cpc, seen>>

\* The password, the epoch and the deletes of the tokens and of the owner's sessions commit.
RCommit ==
  /\ rpc = "locked"
  /\ rpc' = "done"
  /\ epoch' = IF ResetBumpsEpoch THEN 1 ELSE 0
  /\ old' = FALSE
  /\ late' = FALSE
  /\ token' = FALSE
  /\ UNCHANGED <<spc, sstale, cpc, seen>>

Next ==
  \/ SFind \/ SSave \/ CAuth \/ CCheck \/ CInsert \/ RLock \/ RCommit
  \/ UNCHANGED vars

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ epoch \in {0, 1}
  /\ old \in BOOLEAN
  /\ late \in BOOLEAN
  /\ token \in BOOLEAN
  /\ sstale \in BOOLEAN
  /\ seen \in {0, 1}
  /\ spc \in {"start", "found", "signed", "refused"}
  /\ cpc \in {"start", "authed", "checked", "made", "refused"}
  /\ rpc \in {"start", "locked", "done"}

NoOldSessionAfterReset == rpc = "done" => ~((old \/ late) /\ Accepted)

NoOldTokenAfterReset == rpc = "done" => ~token

====
