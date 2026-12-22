---- MODULE UploadClose ----
\* The end of a request whose handler left a goroutine reading the body (ADR 0044). The goroutine
\* reads under the upload's lock; the connection's goroutine, once the handler returned, marks the
\* upload closed, takes the lock, decides where the next request starts, and answers.
\*
\* The body is two bytes. A read waits for the client only when no byte of the body has arrived,
\* and gives up when the socket's read deadline is in the past.
\*
\* The promises:
\*   NextStartsAfterTheBody   a connection that carries on skips exactly the body, never a byte of
\*                            the request after it
\*   AnswerNotHeld            the connection never waits for a read that waits for the client
\*   NothingReadAfterTheEnd   no byte is taken from the connection once the upload was let go
EXTENDS Naturals

CONSTANTS
  \* Plants: each is TRUE in the code, and FALSE brings back the bug its guard keeps out.
  DecidesUnderLock,  \* the connection reads whether the body was begun after it has the lock
  StartRechecks,     \* a first read looks at closed again after it set the body's deadline
  KicksReader        \* a connection that finds the lock taken moves the deadline to the past

VARIABLES
  arrived,   \* bytes of the body the client has sent
  gpc,       \* the goroutine left behind: idle, entered, armed, reading or done
  cpc,       \* the connection: running (the handler), close, try, wait, locked or answered
  lock,      \* who holds the upload's lock: "none", "g" or "c"
  closed,    \* the upload was marked closed
  started,   \* a first read began
  saw,       \* what the connection knew of started before it had the lock
  deadline,  \* the read deadline: "none", "body" or "past"
  left,      \* bytes of the body not read by the goroutine
  failed,    \* a read failed, so the body cannot be trusted
  keep,      \* the connection carries on to the next request
  skips,     \* the connection skips a whole unread body before the next request
  leftAtEnd  \* history: left when the connection answered

vars == <<arrived, gpc, cpc, lock, closed, started, saw, deadline, left, failed, keep, skips, leftAtEnd>>

Body == 2
Ready == arrived > Body - left  \* a byte of the body is there to take

Init ==
  /\ arrived \in 0..Body
  /\ gpc = "idle"
  /\ cpc = "running"
  /\ lock = "none"
  /\ closed = FALSE
  /\ started = FALSE
  /\ saw = FALSE
  /\ deadline = "none"
  /\ left = Body
  /\ failed = FALSE
  /\ keep = FALSE
  /\ skips = FALSE
  /\ leftAtEnd = Body

\* Multipart.ReadRaw, Next, ReadPart: the lock, then the check that the upload is open.
Enter ==
  /\ gpc = "idle" /\ lock = "none"
  /\ IF closed
       THEN gpc' = "done" /\ UNCHANGED lock
       ELSE lock' = "g" /\ gpc' = IF started THEN "reading" ELSE "entered"
  /\ UNCHANGED <<arrived, cpc, closed, started, saw, deadline, left, failed, keep, skips, leftAtEnd>>

\* Multipart.start: the first read marks the body begun and sets the body's deadline.
Start ==
  /\ gpc = "entered"
  /\ started' = TRUE
  /\ deadline' = "body"
  /\ gpc' = "armed"
  /\ UNCHANGED <<arrived, cpc, lock, closed, saw, left, failed, keep, skips, leftAtEnd>>

\* The end of Multipart.start: closed is looked at again.
Recheck ==
  /\ gpc = "armed"
  /\ IF StartRechecks /\ closed
       THEN failed' = TRUE /\ gpc' = "done" /\ lock' = "none"
       ELSE gpc' = "reading" /\ UNCHANGED <<failed, lock>>
  /\ UNCHANGED <<arrived, cpc, closed, started, saw, deadline, left, keep, skips, leftAtEnd>>

\* uploadSource.Fill: the read itself, which leaves the lock.
Read ==
  /\ gpc = "reading"
  /\ lock' = "none"
  /\ \/ /\ failed \/ left = 0
        /\ gpc' = "done"
        /\ UNCHANGED <<left, failed>>
     \/ /\ ~failed /\ left > 0 /\ Ready
        /\ left' = left - 1
        /\ gpc' = "idle"
        /\ UNCHANGED failed
     \/ /\ ~failed /\ left > 0 /\ deadline = "past"
        /\ failed' = TRUE
        /\ gpc' = "done"
        /\ UNCHANGED left
  /\ UNCHANGED <<arrived, cpc, closed, started, saw, deadline, keep, skips, leftAtEnd>>

\* The handler returned.
Return ==
  /\ cpc = "running"
  /\ saw' = started
  /\ cpc' = "close"
  /\ UNCHANGED <<arrived, gpc, lock, closed, started, deadline, left, failed, keep, skips, leftAtEnd>>

\* Multipart.lockKick, in three steps: closed, the lock when it is free, else the deadline.
Close ==
  /\ cpc = "close"
  /\ closed' = TRUE
  /\ cpc' = "try"
  /\ UNCHANGED <<arrived, gpc, lock, started, saw, deadline, left, failed, keep, skips, leftAtEnd>>

Try ==
  /\ cpc = "try"
  /\ IF lock = "none"
       THEN lock' = "c" /\ cpc' = "locked" /\ UNCHANGED deadline
       ELSE cpc' = "wait" /\ UNCHANGED lock
            /\ deadline' = IF KicksReader THEN "past" ELSE deadline
  /\ UNCHANGED <<arrived, gpc, closed, started, saw, left, failed, keep, skips, leftAtEnd>>

Wait ==
  /\ cpc = "wait" /\ lock = "none"
  /\ lock' = "c"
  /\ cpc' = "locked"
  /\ UNCHANGED <<arrived, gpc, closed, started, saw, deadline, left, failed, keep, skips, leftAtEnd>>

\* Exchange.finishUpload under the lock, and what conn.handle makes of it: a body never begun is
\* skipped whole, a body read to its end needs nothing, any other closes the connection.
Decide ==
  /\ cpc = "locked"
  /\ LET begun == IF DecidesUnderLock THEN started ELSE saw IN
       IF begun
         THEN skips' = FALSE /\ keep' = (left = 0 /\ ~failed)
         ELSE skips' = TRUE /\ keep' = ~failed
  /\ lock' = "none"
  /\ leftAtEnd' = left
  /\ cpc' = "answered"
  /\ UNCHANGED <<arrived, gpc, closed, started, saw, deadline, left, failed>>

Next ==
  \/ Enter \/ Start \/ Recheck \/ Read
  \/ Return \/ Close \/ Try \/ Wait \/ Decide
  \/ UNCHANGED vars

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ arrived \in 0..Body
  /\ gpc \in {"idle", "entered", "armed", "reading", "done"}
  /\ cpc \in {"running", "close", "try", "wait", "locked", "answered"}
  /\ lock \in {"none", "g", "c"}
  /\ closed \in BOOLEAN /\ started \in BOOLEAN /\ saw \in BOOLEAN
  /\ deadline \in {"none", "body", "past"}
  /\ left \in 0..Body
  /\ failed \in BOOLEAN /\ keep \in BOOLEAN /\ skips \in BOOLEAN
  /\ leftAtEnd \in 0..Body

NextStartsAfterTheBody ==
  cpc = "answered" /\ keep => (Body - leftAtEnd) + (IF skips THEN Body ELSE 0) = Body

AnswerNotHeld ==
  ~(cpc = "wait" /\ gpc = "reading" /\ ~failed /\ left > 0 /\ ~Ready /\ deadline # "past")

NothingReadAfterTheEnd == cpc = "answered" => left = leftAtEnd

====
