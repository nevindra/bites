---- MODULE SqliteWriterTurn ----
\* The turn on a sqlite.Pool's one writer connection (ADR 0122). A write takes the turn, or is
\* refused when another holds it past the busy timeout, and only then asks database/sql for the
\* connection, a wait that nothing but the call's context bounds. The turn is given back by
\* database/sql, as it takes the connection back (IsValid) or closes it (Close), or by the call
\* itself when it never got the connection.
\*
\* A call may begin a transaction on the connection. SQLite can end that transaction by itself, for a
\* write cut short, a full disk or an I/O error, and the connection is then in autocommit; a statement
\* sent on it after that must be refused, or it is committed on its own.
\*
\* The promises:
\*   TurnHasAUser           the turn is held only by a call that will still give it back
\*   WaitsOnlyForAHandBack  a call that asks for the connection finds it free or on its way back
\*   NothingRunsAlone       no statement of a transaction SQLite ended is committed by itself
CONSTANTS
  Calls,  \* the writes that run at once, model values
  \* Plants: each is TRUE in the code, and FALSE brings back the bug its guard keeps out.
  ReturnGives,     \* IsValid gives the turn back
  CloseGives,      \* Close gives it back, for a connection discarded without IsValid
  CallGives,       \* a call that never got the connection gives it back
  DoneChecksTake,  \* a call gives back only the turn it took
  DiscardGivesOnce, \* Close after IsValid answered false gives nothing back
  RefusesAfterCut   \* a statement on a transaction SQLite ended is refused

VARIABLES
  pc,    \* pc[c]: where the call is
  turn,  \* the call that holds the turn, or "free"
  held,  \* whether a write that does not wait is refused
  conn,  \* the call the one connection is lent to, or "none"
  tx,    \* tx[c]: "none", a transaction "open", or "cut": ended by SQLite, not yet by the call
  alone  \* a statement of a transaction ran by itself

vars == <<pc, turn, held, conn, tx, alone>>

Init ==
  /\ pc = [c \in Calls |-> "start"]
  /\ turn = "free"
  /\ held = FALSE
  /\ conn = "none"
  /\ tx = [c \in Calls |-> "none"]
  /\ alone = FALSE

Goto(c, label) == pc' = [pc EXCEPT ![c] = label]

SetTurn(t) == turn' = t /\ held' = (t # "free")

\* writeGate.take.
Take(c) ==
  /\ pc[c] = "start" /\ turn = "free"
  /\ SetTurn(c)
  /\ Goto(c, "asks")
  /\ UNCHANGED <<conn, tx, alone>>

\* writeGate.await ran out of BusyTimeout: ErrContention.
Refuse(c) ==
  /\ pc[c] = "start" /\ turn # "free"
  /\ Goto(c, "refused")
  /\ UNCHANGED <<turn, held, conn, tx, alone>>

\* database/sql lends the connection: the rows, the transaction or the statement is under way.
Get(c) ==
  /\ pc[c] = "asks" /\ conn = "none"
  /\ conn' = c
  /\ Goto(c, "uses")
  /\ UNCHANGED <<turn, held, tx, alone>>

\* The context ended, or the connection could not be made, before one was lent.
NoConn(c) ==
  /\ pc[c] = "asks"
  /\ Goto(c, "failed")
  /\ UNCHANGED <<turn, held, conn, tx, alone>>

\* conn.BeginTx: the call's statements are a transaction's.
Begin(c) ==
  /\ pc[c] = "uses" /\ tx[c] = "none"
  /\ tx' = [tx EXCEPT ![c] = "open"]
  /\ UNCHANGED <<pc, turn, held, conn, alone>>

\* SQLite rolls the transaction back by itself, as a statement in it fails; the call goes on.
Cut(c) ==
  /\ pc[c] = "uses" /\ tx[c] = "open"
  /\ tx' = [tx EXCEPT ![c] = "cut"]
  /\ UNCHANGED <<pc, turn, held, conn, alone>>

\* A statement the call sends after that: conn.rolledBack refuses it.
Stmt(c) ==
  /\ pc[c] = "uses" /\ tx[c] = "cut"
  /\ alone' = (alone \/ ~RefusesAfterCut)
  /\ UNCHANGED <<pc, turn, held, conn, tx>>

\* putConn calls IsValid before it puts the connection back in the pool.
HandBack(c) ==
  /\ pc[c] = "uses"
  /\ IF ReturnGives THEN SetTurn("free") ELSE UNCHANGED <<turn, held>>
  /\ Goto(c, "returning")
  /\ UNCHANGED <<conn, alone>>
  /\ tx' = [tx EXCEPT ![c] = "none"]

Returned(c) ==
  /\ pc[c] = "returning"
  /\ conn' = "none"
  /\ Goto(c, "ended")
  /\ UNCHANGED <<turn, held, tx, alone>>

\* IsValid answers false: putConn goes on to close the connection.
Invalid(c) ==
  /\ pc[c] = "uses"
  /\ IF ReturnGives THEN SetTurn("free") ELSE UNCHANGED <<turn, held>>
  /\ Goto(c, "discarding")
  /\ UNCHANGED <<conn, alone>>
  /\ tx' = [tx EXCEPT ![c] = "none"]

CloseInvalid(c) ==
  /\ pc[c] = "discarding"
  /\ IF DiscardGivesOnce THEN UNCHANGED <<turn, held>> ELSE SetTurn("free")
  /\ conn' = "none"
  /\ Goto(c, "ended")
  /\ UNCHANGED <<tx, alone>>

\* The connection answered driver.ErrBadConn: database/sql closes it without asking IsValid.
CloseBad(c) ==
  /\ pc[c] = "uses"
  /\ IF CloseGives THEN SetTurn("free") ELSE UNCHANGED <<turn, held>>
  /\ conn' = "none"
  /\ Goto(c, "ended")
  /\ tx' = [tx EXCEPT ![c] = "none"]
  /\ UNCHANGED alone

\* writeGate.done: the call's own give-back, on the path that never got the connection and, for a
\* call that returns no handle, after the connection came back.
Done(c) ==
  /\ pc[c] \in {"failed", "ended"}
  /\ IF (pc[c] = "failed" => CallGives) /\ (turn = c \/ ~DoneChecksTake)
     THEN SetTurn("free")
     ELSE UNCHANGED <<turn, held>>
  /\ Goto(c, "done")
  /\ UNCHANGED <<conn, tx, alone>>

\* A call that handed out rows or a transaction calls done no more.
Leave(c) ==
  /\ pc[c] = "ended"
  /\ Goto(c, "done")
  /\ UNCHANGED <<turn, held, conn, tx, alone>>

Again(c) ==
  /\ pc[c] \in {"done", "refused"}
  /\ Goto(c, "start")
  /\ UNCHANGED <<turn, held, conn, tx, alone>>

Next ==
  \E c \in Calls :
    \/ Take(c) \/ Refuse(c) \/ Get(c) \/ NoConn(c)
    \/ HandBack(c) \/ Returned(c) \/ Invalid(c) \/ CloseInvalid(c) \/ CloseBad(c)
    \/ Done(c) \/ Leave(c) \/ Again(c)
    \/ Begin(c) \/ Cut(c) \/ Stmt(c)

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ pc \in [Calls -> {"start", "asks", "uses", "returning", "discarding", "ended", "failed", "done", "refused"}]
  /\ turn \in Calls \cup {"free"}
  /\ held \in BOOLEAN
  /\ conn \in Calls \cup {"none"}
  /\ tx \in [Calls -> {"none", "open", "cut"}]
  /\ alone \in BOOLEAN

NothingRunsAlone == ~alone

TurnHasAUser == \A c \in Calls : turn = c => pc[c] \in {"asks", "uses", "failed"}

WaitsOnlyForAHandBack ==
  \A c \in Calls : pc[c] = "asks" => conn = "none" \/ pc[conn] \in {"returning", "discarding"}

====
