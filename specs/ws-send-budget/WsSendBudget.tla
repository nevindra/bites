---- MODULE WsSendBudget ----
\* The WebSockets of one instance (ADR 0037): an app-wide send budget, and a cap on the open
\* sockets of one client address. A Send charges the budget in one step; when the charge would
\* pass the budget the socket holding the largest queue is the one closed (the sender itself when
\* it is the largest), the frame is tried again once, and only then is the sender closed. A
\* socket is counted against its address when it opens and until it ends, closed by the server or
\* not.
\*
\* Sizes are in frames: every frame is one unit, Budget is SendQueue's total over the app, and
\* SendQueue is one socket's own bound.
\*
\* The promises:
\*   BudgetNeverExceeded       the bytes queued on all sockets never pass Budget
\*   UsedIsSum                 the app's counter is the sum of the sockets' queues
\*   AddrCap                   no more than Cap sockets of one address are open or closing
\*   TheLargestIsClosedFirst   a refused frame closes the socket holding the largest queue
\*   HonestFrameGoesThrough    a sender is not closed when the frame fits once the largest is closed
EXTENDS Naturals, FiniteSets

CONSTANTS
  Socks,       \* the sockets, model values; each opens once
  Addrs,       \* the client addresses (an IPv6 address counts as its /64)
  Cap,         \* Limits.MaxSocketsPerAddr
  Budget,      \* Limits.SendBudget, in frames
  SendQueue,   \* Limits.SendQueue, in frames
  \* Plants: each is TRUE in the code, and FALSE brings back the bug its guard keeps out.
  ChargeGuard,      \* a Send charges the budget only while it fits
  CloseLargest,     \* a refused frame closes the socket with the largest queue
  RetryAfterClose,  \* the frame is tried again once after the largest was closed
  AddrGuard         \* an upgrade is refused with a 429 at Cap sockets of the address

None == "none"

VARIABLES
  st,       \* st[s]: idle, open, closing (closed by the server, not yet ended), ended or refused (429)
  addr,     \* addr[s]: the address the socket was counted against, or None
  q,        \* q[s]: the frames queued on s
  used,     \* the app's counter of frames queued, which Send charges and a flusher returns
  pending,  \* pending[s]: the socket a refused Send of s chose to close before its retry, or None
  badVictim, \* sticky: a refused frame closed a socket that did not hold the largest queue
  lostFrame  \* sticky: a sender was closed although its frame fit once the victim was closed

vars == <<st, addr, q, used, pending, badVictim, lostFrame>>

Init ==
  /\ st = [s \in Socks |-> "idle"]
  /\ addr = [s \in Socks |-> None]
  /\ q = [s \in Socks |-> 0]
  /\ used = 0
  /\ pending = [s \in Socks |-> None]
  /\ badVictim = FALSE
  /\ lostFrame = FALSE

Counted(a) == {s \in Socks : addr[s] = a /\ st[s] \in {"open", "closing"}}
Open == {s \in Socks : st[s] = "open"}
Largest == {x \in Open : \A y \in Open : q[x] >= q[y]}

\* The upgrade: counted when it opens, or refused before the upgrade.
Arrive(s, a) ==
  /\ st[s] = "idle"
  /\ IF AddrGuard /\ Cardinality(Counted(a)) >= Cap
       THEN /\ st' = [st EXCEPT ![s] = "refused"]
            /\ UNCHANGED addr
       ELSE /\ st' = [st EXCEPT ![s] = "open"]
            /\ addr' = [addr EXCEPT ![s] = a]
  /\ UNCHANGED <<q, used, pending, badVictim, lostFrame>>

\* beginClose with drop: the queue is dropped and its bytes are returned.
Close(s) ==
  /\ st' = [st EXCEPT ![s] = "closing"]
  /\ q' = [q EXCEPT ![s] = 0]
  /\ used' = used - q[s]

\* WS.sendFrame, one frame: over the socket's own bound, charged, or refused by the budget.
Send(s) ==
  /\ st[s] = "open" /\ pending[s] = None
  /\ IF q[s] + 1 > SendQueue
       THEN /\ Close(s)
            /\ UNCHANGED <<addr, pending, badVictim, lostFrame>>
       ELSE IF ~ChargeGuard \/ used + 1 <= Budget
       THEN /\ q' = [q EXCEPT ![s] = q[s] + 1]
            /\ used' = used + 1
            /\ UNCHANGED <<st, addr, pending, badVictim, lostFrame>>
       ELSE \* the budget refuses: the scan chooses whom to close
            \E v \in IF CloseLargest /\ s \notin Largest THEN Largest ELSE {s} :
              /\ badVictim' = (badVictim \/ v \notin Largest)
              /\ IF v = s
                   THEN /\ Close(s)
                        /\ UNCHANGED <<addr, pending, lostFrame>>
                   ELSE /\ pending' = [pending EXCEPT ![s] = v]
                        /\ UNCHANGED <<st, addr, q, used, lostFrame>>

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
  /\ UNCHANGED <<addr, badVictim>>

\* The flusher writes one frame out and returns its bytes.
Flush(s) ==
  /\ st[s] = "open" /\ q[s] > 0
  /\ q' = [q EXCEPT ![s] = q[s] - 1]
  /\ used' = used - 1
  /\ UNCHANGED <<st, addr, pending, badVictim, lostFrame>>

\* WS.end: the connection is over, the queue is given back and the address no longer counts it.
End(s) ==
  /\ st[s] \in {"open", "closing"}
  /\ st' = [st EXCEPT ![s] = "ended"]
  /\ q' = [q EXCEPT ![s] = 0]
  /\ used' = used - q[s]
  /\ UNCHANGED <<addr, pending, badVictim, lostFrame>>

Next ==
  \/ \E s \in Socks, a \in Addrs : Arrive(s, a)
  \/ \E s \in Socks : Send(s) \/ Retry(s) \/ Flush(s) \/ End(s)
  \/ UNCHANGED vars

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ st \in [Socks -> {"idle", "open", "closing", "ended", "refused"}]
  /\ addr \in [Socks -> Addrs \cup {None}]
  /\ q \in [Socks -> 0..SendQueue]
  /\ used \in 0..(Cardinality(Socks) * SendQueue)
  /\ pending \in [Socks -> Socks \cup {None}]

Sum[S \in SUBSET Socks] == IF S = {} THEN 0 ELSE LET x == CHOOSE x \in S : TRUE IN q[x] + Sum[S \ {x}]

BudgetNeverExceeded == used <= Budget

UsedIsSum == used = Sum[Socks]

AddrCap == \A a \in Addrs : Cardinality(Counted(a)) <= Cap

TheLargestIsClosedFirst == ~badVictim

HonestFrameGoesThrough == ~lostFrame

====
