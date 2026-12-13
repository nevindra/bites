---- MODULE BrokerLifecycle ----
\* One Broker of a module (modules/pg/notify, modules/natsbroker, modules/redis/broker) and its
\* subscriptions: its Run, its Close, the connection that drops and comes back, and the Deliver,
\* Gap and Fail it calls (ADR 0081). The actors are the goroutine of Run, the one that calls Close,
\* the ones that subscribe, and the ones that deliver and report a gap.
\*
\* The promises:
\*   FailNeverBesideDeliver  no subscription has failed while a Deliver of it runs
\*   GapBeforeDeliver        no payload of a new connection is delivered before the gap is told
\*   ReturnedIsClosed        a Run that returned left no subscription waiting
\*   NothingAfterClose       once Close returned there is no connection and no open subscription
EXTENDS Naturals

CONSTANTS
  Subs,                \* the subscriptions, model values; each is made once
  \* Plants: each is TRUE in the code, and FALSE brings back the bug its guard keeps out.
  ShutdownOnReturn,    \* Run closes the Broker when it returns, whatever ended it
  RefuseAfterClose,    \* a Run that finds the Broker closed returns without connecting
  FailWaitsForDeliver, \* subscriptions are ended only while no Deliver runs
  GapFirst             \* a gap that is owed is told before the next payload is delivered

VARIABLES
  runSt,    \* idle, running or returned
  closeSt,  \* none, called or returned
  ctxDone,  \* the context given to Run has ended
  closed,   \* the Broker refuses Publish and Subscribe
  live,     \* there is a connection that hears
  st,       \* st[s]: none (not yet made), open or failed
  dl,       \* dl[s]: a Deliver of s is running
  owed,     \* owed[s]: s may have missed payloads and has not been told
  badOrder  \* sticky: a payload was delivered to a subscription that was owed a gap

vars == <<runSt, closeSt, ctxDone, closed, live, st, dl, owed, badOrder>>

Init ==
  /\ runSt = "idle" /\ closeSt = "none" /\ ctxDone = FALSE /\ closed = FALSE /\ live = FALSE
  /\ st = [s \in Subs |-> "none"]
  /\ dl = [s \in Subs |-> FALSE]
  /\ owed = [s \in Subs |-> FALSE]
  /\ badOrder = FALSE

Quiet == \A s \in Subs : st[s] = "open" => ~dl[s]
FailOpen == [s \in Subs |-> IF st[s] = "open" THEN "failed" ELSE st[s]]

\* Broker.Subscribe: refused with a Fail once closed, else open, and owed a gap while down.
Subscribe(s) ==
  /\ st[s] = "none"
  /\ st' = [st EXCEPT ![s] = IF closed THEN "failed" ELSE "open"]
  /\ owed' = [owed EXCEPT ![s] = ~closed /\ ~live]
  /\ UNCHANGED <<runSt, closeSt, ctxDone, closed, live, dl, badOrder>>

\* Broker.Run begins.
RunStart ==
  /\ runSt = "idle"
  /\ runSt' = IF RefuseAfterClose /\ closed THEN "returned" ELSE "running"
  /\ UNCHANGED <<closeSt, ctxDone, closed, live, st, dl, owed, badOrder>>

Connect ==
  /\ runSt = "running" /\ ~live
  /\ live' = TRUE
  /\ UNCHANGED <<runSt, closeSt, ctxDone, closed, st, dl, owed, badOrder>>

\* The connection is lost: every open subscription is owed a gap.
Drop ==
  /\ runSt = "running" /\ live
  /\ live' = FALSE
  /\ owed' = [s \in Subs |-> st[s] = "open"]
  /\ UNCHANGED <<runSt, closeSt, ctxDone, closed, st, dl, badOrder>>

Gap(s) ==
  /\ live /\ st[s] = "open" /\ owed[s]
  /\ owed' = [owed EXCEPT ![s] = FALSE]
  /\ UNCHANGED <<runSt, closeSt, ctxDone, closed, live, st, dl, badOrder>>

DeliverStart(s) ==
  /\ live /\ st[s] = "open" /\ ~dl[s]
  /\ GapFirst => ~owed[s]
  /\ dl' = [dl EXCEPT ![s] = TRUE]
  /\ badOrder' = (badOrder \/ owed[s])
  /\ UNCHANGED <<runSt, closeSt, ctxDone, closed, live, st, owed>>

DeliverEnd(s) ==
  /\ dl[s]
  /\ dl' = [dl EXCEPT ![s] = FALSE]
  /\ UNCHANGED <<runSt, closeSt, ctxDone, closed, live, st, owed, badOrder>>

CtxEnds ==
  /\ ~ctxDone
  /\ ctxDone' = TRUE
  /\ UNCHANGED <<runSt, closeSt, closed, live, st, dl, owed, badOrder>>

\* Broker.Close, first half: the Broker is marked closed and Run is told to end.
Close ==
  /\ closeSt = "none"
  /\ closeSt' = "called"
  /\ closed' = TRUE
  /\ UNCHANGED <<runSt, ctxDone, live, st, dl, owed, badOrder>>

\* Run returns, because its context ended or Close was called.
Return ==
  /\ runSt = "running" /\ (ctxDone \/ closeSt # "none")
  /\ runSt' = "returned"
  /\ live' = FALSE
  /\ IF ShutdownOnReturn
       THEN /\ FailWaitsForDeliver => Quiet
            /\ closed' = TRUE
            /\ st' = FailOpen
       ELSE UNCHANGED <<closed, st>>
  /\ UNCHANGED <<closeSt, ctxDone, dl, owed, badOrder>>

\* Broker.Close, second half: after Run returned (or never started) what is left is ended.
CloseReturns ==
  /\ closeSt = "called" /\ runSt # "running"
  /\ FailWaitsForDeliver => Quiet
  /\ closeSt' = "returned"
  /\ st' = FailOpen
  /\ UNCHANGED <<runSt, ctxDone, closed, live, dl, owed, badOrder>>

Next ==
  \/ RunStart \/ Connect \/ Drop \/ CtxEnds \/ Close \/ Return \/ CloseReturns
  \/ \E s \in Subs : Subscribe(s) \/ Gap(s) \/ DeliverStart(s) \/ DeliverEnd(s)
  \/ UNCHANGED vars

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ runSt \in {"idle", "running", "returned"}
  /\ closeSt \in {"none", "called", "returned"}
  /\ ctxDone \in BOOLEAN /\ closed \in BOOLEAN /\ live \in BOOLEAN /\ badOrder \in BOOLEAN
  /\ st \in [Subs -> {"none", "open", "failed"}]
  /\ dl \in [Subs -> BOOLEAN]
  /\ owed \in [Subs -> BOOLEAN]

FailNeverBesideDeliver == \A s \in Subs : ~(st[s] = "failed" /\ dl[s])

GapBeforeDeliver == ~badOrder

\* While a Close is under way the subscriptions are its to end.
ReturnedIsClosed ==
  (runSt = "returned" /\ closeSt = "none") => (closed /\ \A s \in Subs : st[s] # "open")

NothingAfterClose == closeSt = "returned" => (~live /\ \A s \in Subs : st[s] # "open")

====
