---- MODULE PauseOf ----
\* A decision on a queue's pause, read with Queue.PauseOf in the caller's transaction, against an
\* operator's Queue.Pause through the pool (ADR 0095, "A queue is paused and resumed"). The probe is
\* the caller's transaction: it reads the queue's pause, then resumes it if the pause is its own
\* (reason "auto"), pauses it if it is not paused, and leaves an operator's pause alone; it commits.
\* The operator's Pause holds the queue's row from its first statement to its commit, and replaces
\* the reason of a pause already there. Under READ COMMITTED a statement reads the newest committed
\* row; a lock (FOR UPDATE, an UPDATE, an INSERT's new row) waits for the transaction that holds it.
\*
\* The promises:
\*   NoDecisionOnAStaleRead   the probe's write commits only while the pause is still what it read
\*   OperatorPauseHolds       once both have committed, the queue is paused with the operator's reason
EXTENDS Naturals

CONSTANTS
  \* Plants: each is TRUE in the code; FALSE brings back the bug it guards.
  PauseOfLocks,      \* PauseOf reads the queue's row FOR UPDATE (queries.pauseOf)
  PauseOfMakesRow    \* PauseOf makes the queue's row when there is none (queries.makeQueue)

VARIABLES
  rowExists,  \* the queue's row is committed in the table of queues
  paused,     \* its paused_at is set, committed
  reason,     \* its reason, committed: "none", "auto" (the probe's), "op" (the operator's)
  holder,     \* who holds the row (a lock, or an insert not committed): "none", "probe", "op"
  probe,      \* the probe: "idle", "read", "wrote", "done"
  seen,       \* what its PauseOf read: [p |-> paused, r |-> reason]
  write,      \* what it decided: "nothing", "resume", "pause"
  op,         \* the operator's Pause: "idle", "holding", "done"
  stale       \* the probe's write committed on a pause that was no longer what it read (history)

vars == <<rowExists, paused, reason, holder, probe, seen, write, op, stale>>

\* The queue's row as it may be when the two start: none (no instance has claimed it), not
\* paused, paused by the probe, paused by the operator.
Starts == {[e |-> FALSE, p |-> FALSE, r |-> "none"], [e |-> TRUE, p |-> FALSE, r |-> "none"],
           [e |-> TRUE, p |-> TRUE, r |-> "auto"], [e |-> TRUE, p |-> TRUE, r |-> "op"]}

Init ==
  /\ \E s \in Starts : rowExists = s.e /\ paused = s.p /\ reason = s.r
  /\ holder = "none" /\ probe = "idle" /\ seen = [p |-> FALSE, r |-> "none"]
  /\ write = "nothing" /\ op = "idle" /\ stale = FALSE

\* Queue.PauseOf in the probe's transaction. With the row: SELECT ... FOR UPDATE waits for its
\* holder and holds it. Without it: makeQueue inserts it, after an insert in flight, and the new row
\* holds it. With a plant off it is a plain read of the newest committed row, holding nothing.
ProbeRead ==
  /\ probe = "idle"
  /\ IF (rowExists /\ PauseOfLocks) \/ (~rowExists /\ PauseOfMakesRow)
       THEN /\ holder = "none"
            /\ holder' = "probe"
       ELSE UNCHANGED holder
  /\ seen' = [p |-> paused, r |-> reason]
  /\ probe' = "read"
  /\ UNCHANGED <<rowExists, paused, reason, write, op, stale>>

\* The probe's Pause or Resume in the same transaction: its write holds the row (a no-op when the
\* PauseOf holds it already). It decides on what PauseOf read.
ProbeWrite ==
  /\ probe = "read"
  /\ LET w == IF seen.p /\ seen.r = "auto" THEN "resume"
              ELSE IF ~seen.p THEN "pause" ELSE "nothing"
     IN /\ write' = w
        /\ IF w = "nothing"
             THEN UNCHANGED holder
             ELSE /\ holder \in {"none", "probe"}
                  /\ holder' = "probe"
  /\ probe' = "wrote"
  /\ UNCHANGED <<rowExists, paused, reason, seen, op, stale>>

\* The probe's transaction commits: its write lands and the row is let go.
ProbeCommit ==
  /\ probe = "wrote"
  /\ stale' = (stale \/ (write # "nothing" /\ (paused # seen.p \/ reason # seen.r)))
  /\ rowExists' = (rowExists \/ holder = "probe")
  /\ paused' = CASE write = "resume" -> FALSE [] write = "pause" -> TRUE [] OTHER -> paused
  /\ reason' = CASE write = "resume" -> "none" [] write = "pause" -> "auto" [] OTHER -> reason
  /\ holder' = IF holder = "probe" THEN "none" ELSE holder
  /\ probe' = "done"
  /\ UNCHANGED <<seen, write, op>>

\* The operator's Queue.Pause through the pool: its PauseOf and its upsert hold the row, or insert it.
OpBegin ==
  /\ op = "idle" /\ holder = "none"
  /\ holder' = "op" /\ op' = "holding"
  /\ UNCHANGED <<rowExists, paused, reason, probe, seen, write, stale>>

\* Its transaction commits: the queue is paused with the operator's reason.
OpCommit ==
  /\ op = "holding"
  /\ rowExists' = TRUE /\ paused' = TRUE /\ reason' = "op"
  /\ holder' = "none" /\ op' = "done"
  /\ UNCHANGED <<probe, seen, write, stale>>

Next == ProbeRead \/ ProbeWrite \/ ProbeCommit \/ OpBegin \/ OpCommit

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ rowExists \in BOOLEAN /\ paused \in BOOLEAN /\ reason \in {"none", "auto", "op"}
  /\ holder \in {"none", "probe", "op"} /\ probe \in {"idle", "read", "wrote", "done"}
  /\ seen \in [p : BOOLEAN, r : {"none", "auto", "op"}]
  /\ write \in {"nothing", "resume", "pause"} /\ op \in {"idle", "holding", "done"}
  /\ stale \in BOOLEAN

NoDecisionOnAStaleRead == ~stale

OperatorPauseHolds == (op = "done" /\ probe = "done") => (paused /\ reason = "op")
====
