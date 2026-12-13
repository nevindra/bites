---- MODULE WsSendBudget ----
\* The WebSockets and event readers of one instance (ADR 0037): an app-wide send budget, and a cap
\* on the open sockets of one client address. A Send charges the budget in one step; when the charge
\* would pass the budget the queue holding the most is the one closed (the sender itself when it
\* holds the most), the frame is tried again once, and only then is the sender closed. A socket is
\* counted against its address when it opens and until it ends, closed by the server or not. An
\* event reader is an event stream a topic feeds: its stream takes the queued frames as a batch,
\* writes it and gives it back, and the batch counts against the reader's bound and the budget
\* until then, even once the reader was closed.
\*
\* Sizes are in frames: every frame is one unit, Budget is SendQueue's total over the app, and
\* SendQueue is one socket's own bound.
\*
\* The promises:
\*   BudgetNeverExceeded       the bytes queued on all sockets never pass Budget
\*   UsedIsSum                 the app's counter is the sum of the sockets' queues
\*   AddrCap                   no more than Cap sockets of one address are open or closing
\*   TheLargestIsClosedFirst   a refused frame closes the socket or reader holding the most
\*   ReaderBounded             what waits on a reader, the batch being written included, is within
\*                             its own bound
\*   HonestFrameGoesThrough    a sender is not closed when the frame fits once the largest is closed
EXTENDS Naturals, FiniteSets

CONSTANTS
  Socks,       \* the sockets and event readers, model values; each opens once
  Readers,     \* those of Socks that are event readers: no address, and a batch in flight
  Addrs,       \* the client addresses (an IPv6 address counts as its /64)
  Cap,         \* Limits.MaxSocketsPerAddr
  Budget,      \* Limits.SendBudget, in frames
  SendQueue,   \* Limits.SendQueue, in frames
  \* Plants: each is TRUE in the code, and FALSE brings back the bug its guard keeps out.
  ChargeGuard,      \* a Send charges the budget only while it fits
  CloseLargest,     \* a refused frame closes the socket with the largest queue
  RetryAfterClose,  \* the frame is tried again once after the largest was closed
  AddrGuard,        \* an upgrade is refused with a 429 at Cap sockets of the address
  ReaderScanned,    \* the scan of a refused frame looks at the event readers too
  InFlightCounted   \* the batch a reader is writing counts against its bound

None == "none"

VARIABLES
  st,       \* st[s]: idle, open, closing (closed by the server, not yet ended), ended or refused (429)
  addr,     \* addr[s]: the address the socket was counted against, or None
  q,        \* q[s]: the frames queued on s
  f,        \* f[s]: the frames of the batch a reader took and has not given back; 0 for a socket
  used,     \* the app's counter of frames queued, which Send charges and a flusher returns
  pending,  \* pending[s]: the socket a refused Send of s chose to close before its retry, or None
  badVictim, \* sticky: a refused frame closed a socket that did not hold the largest queue
  lostFrame  \* sticky: a sender was closed although its frame fit once the victim was closed

vars == <<st, addr, q, f, used, pending, badVictim, lostFrame>>

Init ==
  /\ st = [s \in Socks |-> "idle"]
  /\ addr = [s \in Socks |-> None]
  /\ q = [s \in Socks |-> 0]
  /\ f = [s \in Socks |-> 0]
  /\ used = 0
  /\ pending = [s \in Socks |-> None]
  /\ badVictim = FALSE
  /\ lostFrame = FALSE

Counted(a) == {s \in Socks : addr[s] = a /\ st[s] \in {"open", "closing"}}
Open == {s \in Socks : st[s] = "open"}
Held(x) == q[x] + f[x]
MostOf(S) == {x \in S : \A y \in S : Held(x) >= Held(y)}
Largest == MostOf(Open)
\* What the scan of a refused frame of s sees: every open queue, the sender's own included.
Found(s) == MostOf(IF ReaderScanned THEN Open ELSE (Open \ Readers) \cup {s})

\* The upgrade: counted when it opens, or refused before the upgrade. A reader has no address cap.
Arrive(s, a) ==
  /\ st[s] = "idle"
  /\ IF s \notin Readers /\ AddrGuard /\ Cardinality(Counted(a)) >= Cap
       THEN /\ st' = [st EXCEPT ![s] = "refused"]
            /\ UNCHANGED addr
       ELSE /\ st' = [st EXCEPT ![s] = "open"]
            /\ addr' = IF s \in Readers THEN addr ELSE [addr EXCEPT ![s] = a]
  /\ UNCHANGED <<q, f, used, pending, badVictim, lostFrame>>

\* beginClose with drop: the queue is dropped and its bytes are returned.
Close(s) ==
  /\ st' = [st EXCEPT ![s] = "closing"]
  /\ q' = [q EXCEPT ![s] = 0]
  /\ used' = used - q[s]

\* What a frame more would make of s's own queue, as s's bound counts it.
Grown(s) == q[s] + 1 + (IF s \in Readers /\ InFlightCounted THEN f[s] ELSE 0)

\* One frame sent to s (WS.send, EventQueue.push): over its own bound, charged, or refused by the
\* budget.
Send(s) ==
  /\ st[s] = "open" /\ pending[s] = None
  /\ IF Grown(s) > SendQueue
       THEN /\ Close(s)
            /\ UNCHANGED <<addr, f, pending, badVictim, lostFrame>>
       ELSE IF ~ChargeGuard \/ used + 1 <= Budget
       THEN /\ q' = [q EXCEPT ![s] = q[s] + 1]
            /\ used' = used + 1
            /\ UNCHANGED <<st, addr, f, pending, badVictim, lostFrame>>
       ELSE \* the budget refuses: the scan chooses whom to close
            \E v \in IF CloseLargest /\ s \notin Found(s) THEN Found(s) ELSE {s} :
              /\ badVictim' = (badVictim \/ v \notin Largest)
              /\ IF v = s
                   THEN /\ Close(s)
                        /\ UNCHANGED <<addr, f, pending, lostFrame>>
                   ELSE /\ pending' = [pending EXCEPT ![s] = v]
                        /\ UNCHANGED <<st, addr, q, f, used, lostFrame>>

\* The close of the chosen socket, and the one retry of the frame; the sender is closed when the
\* budget still refuses it. A sender that ended meanwhile gets ErrWSClosed and does nothing.
Retry(s) ==
  /\ pending[s] # None
  /\ LET v == pending[s]
         usedAfter == IF st[v] = "open" THEN used - q[v] ELSE used
         qAfter == IF st[v] = "open" THEN [q EXCEPT ![v] = 0] ELSE q
         stAfter == IF st[v] = "open" THEN [st EXCEPT ![v] = "closing"] ELSE st
     IN /\ pending' = [pending EXCEPT ![s] = None]
        /\ IF st[s] # "open"
             THEN /\ UNCHANGED <<st, q, used, lostFrame>>
             ELSE IF RetryAfterClose /\ usedAfter + 1 <= Budget
             THEN /\ q' = [qAfter EXCEPT ![s] = qAfter[s] + 1]
                  /\ used' = usedAfter + 1
                  /\ st' = stAfter
                  /\ UNCHANGED lostFrame
             ELSE /\ st' = [stAfter EXCEPT ![s] = "closing"]
                  /\ q' = [qAfter EXCEPT ![s] = 0]
                  /\ used' = usedAfter - qAfter[s]
                  /\ lostFrame' = (lostFrame \/ usedAfter + 1 <= Budget)
  /\ UNCHANGED <<addr, f, badVictim>>

\* The flusher writes one frame out and returns its bytes.
Flush(s) ==
  /\ s \notin Readers /\ st[s] = "open" /\ q[s] > 0
  /\ q' = [q EXCEPT ![s] = q[s] - 1]
  /\ used' = used - 1
  /\ UNCHANGED <<st, addr, f, pending, badVictim, lostFrame>>

\* EventQueue.Take: the stream takes all that is queued as the batch it writes next.
Take(s) ==
  /\ s \in Readers /\ st[s] = "open" /\ f[s] = 0 /\ q[s] > 0
  /\ f' = [f EXCEPT ![s] = q[s]]
  /\ q' = [q EXCEPT ![s] = 0]
  /\ UNCHANGED <<st, addr, used, pending, badVictim, lostFrame>>

\* EventQueue.Done: the batch was written and its bytes return, closed meanwhile or not.
Done(s) ==
  /\ st[s] \in {"open", "closing"} /\ f[s] > 0
  /\ f' = [f EXCEPT ![s] = 0]
  /\ used' = used - f[s]
  /\ UNCHANGED <<st, addr, q, pending, badVictim, lostFrame>>

\* WS.end, EventQueue.Close: the connection is over, what it holds is given back and the address no
\* longer counts it. A batch whose client never reads ends here too, by the write deadline or the
\* drop of a closed reader's connection.
End(s) ==
  /\ st[s] \in {"open", "closing"}
  /\ st' = [st EXCEPT ![s] = "ended"]
  /\ q' = [q EXCEPT ![s] = 0]
  /\ f' = [f EXCEPT ![s] = 0]
  /\ used' = used - q[s] - f[s]
  /\ UNCHANGED <<addr, pending, badVictim, lostFrame>>

Next ==
  \/ \E s \in Socks, a \in Addrs : Arrive(s, a)
  \/ \E s \in Socks : Send(s) \/ Retry(s) \/ Flush(s) \/ Take(s) \/ Done(s) \/ End(s)
  \/ UNCHANGED vars

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ st \in [Socks -> {"idle", "open", "closing", "ended", "refused"}]
  /\ addr \in [Socks -> Addrs \cup {None}]
  /\ q \in [Socks -> 0..SendQueue]
  /\ f \in [Socks -> 0..SendQueue]
  /\ used \in 0..(Cardinality(Socks) * SendQueue)
  /\ pending \in [Socks -> Socks \cup {None}]

Sum[S \in SUBSET Socks] == IF S = {} THEN 0 ELSE LET x == CHOOSE x \in S : TRUE IN Held(x) + Sum[S \ {x}]

BudgetNeverExceeded == used <= Budget

UsedIsSum == used = Sum[Socks]

AddrCap == \A a \in Addrs : Cardinality(Counted(a)) <= Cap

TheLargestIsClosedFirst == ~badVictim

ReaderBounded == \A r \in Readers : Held(r) <= SendQueue

HonestFrameGoesThrough == ~lostFrame

====
