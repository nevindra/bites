---- MODULE SessionRevoke ----
\* A request that changes a stored session, one that only slides it and a sign-out everywhere,
\* on one owner's sessions (ADR 0056). The browser holds s0 and another device holds s2. The
\* request W loads s0, Sets the session (saved after the handler under the new id s1), and may
\* call RevokeOthers after the Set. The request R loads s0, due for a refresh. Revoke is
\* Sessions.RevokeOwner, at any moment. Each store call is one step.
\*
\* The promises:
\*   RevokeHolds       once RevokeOwner returned, no session that a request loaded before it
\*                     leaves a row behind
\*   NoStaleRefresh    no answer leaves the server with a refreshed cookie of a session that has
\*                     ended already
\*   BrowserSignedIn   with no revoke, the browser ends with a cookie that opens (not kept: an
\*                     answer can overtake another on the network, FlightRace.cfg)
EXTENDS Naturals

CONSTANTS
  \* Plants: each is TRUE in the code, and FALSE brings back the bug its guard keeps out.
  KeepsLoadedId,        \* RevokeOthers after a Set keeps the loaded id, for Renew to find
  RenewChecks,          \* the save of a Set writes only while the loaded id still has a row
  RefreshAfterHandler   \* a refresh is made once the handler returned, not when the session loads

Ids == {"s0", "s1", "s2"}

VARIABLES
  rows,        \* rows[i]: the store holds the session i
  revoked,     \* RevokeOwner returned
  wpc,         \* W: start, loaded, others, settle, done, ended (a 401) or gone (no session)
  unchecked,   \* W forgot the loaded id, so its save looks for nothing
  rpc,         \* R: start, loaded, done or gone
  wire,        \* the cookies of answers on their way to the browser
  browser,     \* the id of the cookie the browser holds
  stale        \* history: an answer left with the refreshed cookie of an ended session

vars == <<rows, revoked, wpc, unchecked, rpc, wire, browser, stale>>

Init ==
  /\ rows = [i \in Ids |-> i # "s1"]
  /\ revoked = FALSE
  /\ wpc = "start"
  /\ unchecked = FALSE
  /\ rpc = "start"
  /\ wire = {}
  /\ browser = "s0"
  /\ stale = FALSE

\* The Provider of Session[T] of W.
WStart ==
  /\ wpc = "start"
  /\ wpc' = IF rows["s0"] THEN "loaded" ELSE "gone"
  /\ UNCHANGED <<rows, revoked, unchecked, rpc, wire, browser, stale>>

\* The Provider of Session[T] of R. Before #42 it slid the session here.
RStart ==
  /\ rpc = "start"
  /\ rpc' = IF rows["s0"] THEN "loaded" ELSE "gone"
  /\ UNCHANGED <<rows, revoked, wpc, unchecked, wire, browser, stale>>

\* Session.RevokeOthers after the Set: it looks for the id it keeps, then deletes the rest.
WRevokeOthers ==
  /\ wpc = "loaded"
  /\ wpc' = "others"
  /\ IF KeepsLoadedId
       THEN /\ rows' = IF rows["s0"] THEN [i \in Ids |-> i = "s0"] ELSE rows
            /\ UNCHANGED unchecked
       ELSE /\ rows' = [i \in Ids |-> FALSE]
            /\ unchecked' = TRUE
  /\ UNCHANGED <<revoked, rpc, wire, browser, stale>>

\* The handler returned: the step after it saves the Set, by Store.Renew.
WSave ==
  /\ wpc \in {"loaded", "others"}
  /\ IF rows["s0"] \/ unchecked \/ ~RenewChecks
       THEN /\ rows' = [rows EXCEPT !["s1"] = TRUE]
            /\ wpc' = "settle"
       ELSE /\ wpc' = "ended"
            /\ UNCHANGED rows
  /\ UNCHANGED <<revoked, unchecked, rpc, wire, browser, stale>>

\* The head of W's answer is completed with the new cookie: the old id is deleted.
WSettle ==
  /\ wpc = "settle"
  /\ wpc' = "done"
  /\ rows' = [rows EXCEPT !["s0"] = FALSE]
  /\ wire' = wire \union {"s1"}
  /\ UNCHANGED <<revoked, unchecked, rpc, browser, stale>>

\* R's handler returned: the refresh is Store.Touch, which finds the row or sends no cookie.
RAfter ==
  /\ rpc = "loaded"
  /\ rpc' = "done"
  /\ IF RefreshAfterHandler
       THEN /\ wire' = IF rows["s0"] THEN wire \union {"s0"} ELSE wire
            /\ UNCHANGED stale
       ELSE /\ wire' = wire \union {"s0"}
            /\ stale' = (stale \/ ~rows["s0"])
  /\ UNCHANGED <<rows, revoked, wpc, unchecked, browser>>

\* Sessions.RevokeOwner.
Revoke ==
  /\ ~revoked
  /\ revoked' = TRUE
  /\ rows' = [i \in Ids |-> FALSE]
  /\ UNCHANGED <<wpc, unchecked, rpc, wire, browser, stale>>

\* An answer reaches the browser, in any order.
Deliver ==
  /\ \E c \in wire :
       /\ browser' = c
       /\ wire' = wire \ {c}
  /\ UNCHANGED <<rows, revoked, wpc, unchecked, rpc, stale>>

Next ==
  \/ WStart \/ RStart \/ WRevokeOthers \/ WSave \/ WSettle \/ RAfter \/ Revoke \/ Deliver
  \/ UNCHANGED vars

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ rows \in [Ids -> BOOLEAN]
  /\ revoked \in BOOLEAN
  /\ wpc \in {"start", "loaded", "others", "settle", "done", "ended", "gone"}
  /\ unchecked \in BOOLEAN
  /\ rpc \in {"start", "loaded", "done", "gone"}
  /\ wire \subseteq Ids
  /\ browser \in Ids
  /\ stale \in BOOLEAN

RevokeHolds == revoked => \A i \in Ids : ~rows[i]

NoStaleRefresh == ~stale

BrowserSignedIn ==
  (wpc = "done" /\ rpc = "done" /\ wire = {} /\ ~revoked) => rows[browser]

====
