---- MODULE SqliteWriterTurn ----
\* The turn on a sqlite.Pool's one writer connection (ADR 0122). A write takes the turn, or is
\* refused when another holds it past the busy timeout, and only then asks database/sql for the
\* connection, a wait that nothing but the call's context bounds. The turn is given back by
\* database/sql, as it takes the connection back (IsValid) or closes it (Close), or by the call
\* itself when it never got the connection.
\*
\* The promises:
\*   TurnHasAUser           the turn is held only by a call that will still give it back
\*   WaitsOnlyForAHandBack  a call that asks for the connection finds it free or on its way back
CONSTANTS
  Calls,  \* the writes that run at once, model values
  \* Plants: each is TRUE in the code, and FALSE brings back the bug its guard keeps out.
  ReturnGives,     \* IsValid gives the turn back
  CloseGives,      \* Close gives it back, for a connection discarded without IsValid
  CallGives,       \* a call that never got the connection gives it back
  DoneChecksTake,  \* a call gives back only the turn it took
  DiscardGivesOnce \* Close after IsValid answered false gives nothing back

VARIABLES
  pc,    \* pc[c]: where the call is
  turn,  \* the call that holds the turn, or "free"
  held,  \* whether a write that does not wait is refused
  conn   \* the call the one connection is lent to, or "none"

vars == <<pc, turn, held, conn>>

Init ==
  /\ pc = [c \in Calls |-> "start"]
  /\ turn = "free"
  /\ held = FALSE
  /\ conn = "none"

Goto(c, label) == pc' = [pc EXCEPT ![c] = label]

SetTurn(t) == turn' = t /\ held' = (t # "free")

\* writeGate.take.
Take(c) ==
  /\ pc[c] = "start" /\ turn = "free"
  /\ SetTurn(c)
  /\ Goto(c, "asks")
  /\ UNCHANGED conn

\* writeGate.await ran out of BusyTimeout: ErrContention.
Refuse(c) ==
  /\ pc[c] = "start" /\ turn # "free"
  /\ Goto(c, "refused")
  /\ UNCHANGED <<turn, held, conn>>

\* database/sql lends the connection: the rows, the transaction or the statement is under way.
Get(c) ==
  /\ pc[c] = "asks" /\ conn = "none"
  /\ conn' = c
  /\ Goto(c, "uses")
  /\ UNCHANGED <<turn, held>>

\* The context ended, or the connection could not be made, before one was lent.
NoConn(c) ==
  /\ pc[c] = "asks"
  /\ Goto(c, "failed")
  /\ UNCHANGED <<turn, held, conn>>

\* putConn calls IsValid before it puts the connection back in the pool.
HandBack(c) ==
  /\ pc[c] = "uses"
  /\ IF ReturnGives THEN SetTurn("free") ELSE UNCHANGED <<turn, held>>
  /\ Goto(c, "returning")
  /\ UNCHANGED conn

Returned(c) ==
  /\ pc[c] = "returning"
  /\ conn' = "none"
  /\ Goto(c, "ended")
  /\ UNCHANGED <<turn, held>>

\* IsValid answers false: putConn goes on to close the connection.
Invalid(c) ==
  /\ pc[c] = "uses"
  /\ IF ReturnGives THEN SetTurn("free") ELSE UNCHANGED <<turn, held>>
  /\ Goto(c, "discarding")
  /\ UNCHANGED conn

CloseInvalid(c) ==
  /\ pc[c] = "discarding"
  /\ IF DiscardGivesOnce THEN UNCHANGED <<turn, held>> ELSE SetTurn("free")
  /\ conn' = "none"
  /\ Goto(c, "ended")

\* The connection answered driver.ErrBadConn: database/sql closes it without asking IsValid.
CloseBad(c) ==
  /\ pc[c] = "uses"
  /\ IF CloseGives THEN SetTurn("free") ELSE UNCHANGED <<turn, held>>
  /\ conn' = "none"
  /\ Goto(c, "ended")

\* writeGate.done: the call's own give-back, on the path that never got the connection and, for a
\* call that returns no handle, after the connection came back.
Done(c) ==
  /\ pc[c] \in {"failed", "ended"}
  /\ IF (pc[c] = "failed" => CallGives) /\ (turn = c \/ ~DoneChecksTake)
     THEN SetTurn("free")
     ELSE UNCHANGED <<turn, held>>
  /\ Goto(c, "done")
  /\ UNCHANGED conn

\* A call that handed out rows or a transaction calls done no more.
Leave(c) ==
  /\ pc[c] = "ended"
  /\ Goto(c, "done")
  /\ UNCHANGED <<turn, held, conn>>

Again(c) ==
  /\ pc[c] \in {"done", "refused"}
  /\ Goto(c, "start")
  /\ UNCHANGED <<turn, held, conn>>

Next ==
  \E c \in Calls :
    \/ Take(c) \/ Refuse(c) \/ Get(c) \/ NoConn(c)
    \/ HandBack(c) \/ Returned(c) \/ Invalid(c) \/ CloseInvalid(c) \/ CloseBad(c)
    \/ Done(c) \/ Leave(c) \/ Again(c)

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ pc \in [Calls -> {"start", "asks", "uses", "returning", "discarding", "ended", "failed", "done", "refused"}]
  /\ turn \in Calls \cup {"free"}
  /\ held \in BOOLEAN
  /\ conn \in Calls \cup {"none"}

TurnHasAUser == \A c \in Calls : turn = c => pc[c] \in {"asks", "uses", "failed"}

WaitsOnlyForAHandBack ==
  \A c \in Calls : pc[c] = "asks" => conn = "none" \/ pc[conn] \in {"returning", "discarding"}

====
