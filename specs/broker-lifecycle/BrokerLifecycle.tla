---- MODULE BrokerLifecycle ----
\* One Broker of a module (modules/pg/notify, modules/natsbroker, modules/redis/broker), its
\* subscriptions and its publishes: its Run, its Close, the connection that drops and comes back,
\* the server that refuses the subscription and takes it again, and the Deliver, Gap and Fail it
\* calls (ADR 0081, ADR 0094, ADR 0117). The actors are the goroutine of Run, the one that calls
\* Close, the ones that subscribe, the ones that deliver and report a gap, and, for a publish, the
\* publisher, the client's reader and the client's error handler.
\*
\* The promises:
\*   FailNeverBesideDeliver   no subscription has failed while a Deliver of it runs
\*   DeliveredBetweenItsGaps  a payload is delivered after the gap of every loss before its
\*                            connection, and before the gap of every loss after it
\*   ReturnedIsClosed         a Run that returned left no subscription waiting
\*   NothingAfterClose        once Close returned there is no connection and no open subscription
\*   RefusedHoldsNone         while the server is known to refuse the subscription, none is open
\*   RefusedIsSaid            a publish the server refused does not return success
\*   AReportWaitedForComes    a publish never waits for a report the error handler has passed
EXTENDS Naturals, Sequences

CONSTANTS
  Subs,                \* the subscriptions, model values; each is made once
  MaxLosses,           \* how many times the connection may be lost
  MaxMsgs,             \* how many payloads may be queued for one subscription
  Refusing,            \* the server may take the subscription away and give it back
  Publishing,          \* one publish is made
  \* Plants: each is TRUE in the code, and FALSE brings back the bug its guard keeps out.
  ShutdownOnReturn,    \* Run closes the Broker when it returns, whatever ended it
  RefuseAfterClose,    \* a Run that finds the Broker closed returns without connecting
  FailWaitsForDeliver, \* subscriptions are ended only while no Deliver runs
  GapFirst,            \* a gap that is owed is told before the next payload is delivered
  OldFirst,            \* a gap is told after the payloads queued before the loss
  RefuseFails,         \* a refused subscription ends every subscription
  AwaitReport,         \* a publish is confirmed only once the error handler has said what was refused
  AwaitUnderLock       \* the client's last error is read and awaited in one step

VARIABLES
  runSt,    \* idle, running or returned
  closeSt,  \* none, called or returned
  ctxDone,  \* the context given to Run has ended
  closed,   \* the Broker refuses Publish and Subscribe
  live,     \* there is a connection that hears
  st,       \* st[s]: none (not yet made), open or failed
  dl,       \* dl[s]: a Deliver of s is running
  cur,      \* cur[s]: how many losses preceded the connection of the payload being delivered
  q,        \* q[s]: the payloads queued for s, each as how many losses preceded its connection
  losses,   \* how many times the connection was lost
  told,     \* told[s]: the losses s knows of, by a gap or by being made after them
  missed,   \* missed[s]: s was made while there was no connection, and has not been told
  badOrder, \* sticky: a payload was delivered on the wrong side of a gap
  denied,   \* the server refuses the subscription
  refused,  \* the Broker knows it does
  pub,      \* the publish: none, sent, answered, ok or refused
  forbidden,\* the server refuses it
  read,     \* how many refusals the client's reader has read; the last is the client's last error
  handled,  \* how many of them the error handler has been given, in order
  awaited,  \* the refusal the publish's round waits for
  await     \* that wait: none, read (the last error is read), waiting or given

lifecycle == <<runSt, closeSt, ctxDone, closed>>
publishing == <<pub, forbidden, read, handled, awaited, await>>
vars == <<runSt, closeSt, ctxDone, closed, live, st, dl, cur, q, losses, told, missed, badOrder,
          denied, refused, pub, forbidden, read, handled, awaited, await>>

Init ==
  /\ runSt = "idle" /\ closeSt = "none" /\ ctxDone = FALSE /\ closed = FALSE /\ live = FALSE
  /\ st = [s \in Subs |-> "none"]
  /\ dl = [s \in Subs |-> FALSE]
  /\ cur = [s \in Subs |-> 0]
  /\ q = [s \in Subs |-> <<>>]
  /\ losses = 0
  /\ told = [s \in Subs |-> 0]
  /\ missed = [s \in Subs |-> FALSE]
  /\ badOrder = FALSE /\ denied = FALSE /\ refused = FALSE
  /\ pub = "none" /\ forbidden = FALSE /\ read = 0 /\ handled = 0 /\ awaited = 0 /\ await = "none"

Quiet == \A s \in Subs : st[s] = "open" => ~dl[s]
FailOpen == [s \in Subs |-> IF st[s] = "open" THEN "failed" ELSE st[s]]

\* Broker.Subscribe: refused with a Fail once closed or while the server refuses, else open, and
\* owed a gap while down.
Subscribe(s) ==
  /\ st[s] = "none"
  /\ st' = [st EXCEPT ![s] = IF closed \/ (refused /\ RefuseFails) THEN "failed" ELSE "open"]
  /\ missed' = [missed EXCEPT ![s] = ~closed /\ ~live]
  /\ told' = [told EXCEPT ![s] = losses]
  /\ UNCHANGED <<lifecycle, live, dl, cur, q, losses, badOrder, denied, refused, publishing>>

\* Broker.Run begins.
RunStart ==
  /\ runSt = "idle"
  /\ runSt' = IF RefuseAfterClose /\ closed THEN "returned" ELSE "running"
  /\ UNCHANGED <<closeSt, ctxDone, closed, live, st, dl, cur, q, losses, told, missed, badOrder,
                 denied, refused, publishing>>

\* The connection is made and the subscription confirmed.
Connect ==
  /\ runSt = "running" /\ ~live /\ ~denied
  /\ live' = TRUE
  /\ refused' = FALSE
  /\ UNCHANGED <<lifecycle, st, dl, cur, q, losses, told, missed, badOrder, denied, publishing>>

Drop ==
  /\ runSt = "running" /\ live /\ losses < MaxLosses
  /\ live' = FALSE
  /\ losses' = losses + 1
  /\ UNCHANGED <<lifecycle, st, dl, cur, q, told, missed, badOrder, denied, refused, publishing>>

\* The client queues a payload of the connection it has.
Arrive(s) ==
  /\ live /\ st[s] = "open" /\ Len(q[s]) < MaxMsgs
  /\ q' = [q EXCEPT ![s] = Append(@, losses)]
  /\ UNCHANGED <<lifecycle, live, st, dl, cur, losses, told, missed, badOrder, denied, refused,
                 publishing>>

\* The gap of loss k may be told: a connection was made after it, and nothing queued before it
\* is still to be delivered (natsbroker's catchUp; the other brokers deliver and tell on one
\* goroutine).
Eligible(s, k) ==
  /\ k < losses \/ live
  /\ OldFirst => /\ \A i \in 1..Len(q[s]) : q[s][i] >= k
                 /\ dl[s] => cur[s] >= k

Gap(s) ==
  /\ st[s] = "open"
  /\ \/ \E k \in (told[s] + 1)..losses :
          /\ Eligible(s, k)
          /\ told' = [told EXCEPT ![s] = k]
     \/ /\ missed[s] /\ live /\ told[s] = losses
        /\ UNCHANGED told
  /\ missed' = [missed EXCEPT ![s] = FALSE]
  /\ UNCHANGED <<lifecycle, live, st, dl, cur, q, losses, badOrder, denied, refused, publishing>>

DeliverStart(s) ==
  /\ st[s] = "open" /\ ~dl[s] /\ Len(q[s]) > 0
  /\ GapFirst => /\ told[s] >= Head(q[s])
                 /\ ~(missed[s] /\ live /\ told[s] = losses)
  /\ dl' = [dl EXCEPT ![s] = TRUE]
  /\ cur' = [cur EXCEPT ![s] = Head(q[s])]
  /\ q' = [q EXCEPT ![s] = Tail(@)]
  /\ badOrder' = (badOrder \/ told[s] # Head(q[s]))
  /\ UNCHANGED <<lifecycle, live, st, losses, told, missed, denied, refused, publishing>>

DeliverEnd(s) ==
  /\ dl[s]
  /\ dl' = [dl EXCEPT ![s] = FALSE]
  /\ cur' = [cur EXCEPT ![s] = 0]
  /\ UNCHANGED <<lifecycle, live, st, q, losses, told, missed, badOrder, denied, refused,
                 publishing>>

\* The server takes the permission, or gives it back.
Deny ==
  /\ Refusing /\ ~denied
  /\ denied' = TRUE
  /\ UNCHANGED <<lifecycle, live, st, dl, cur, q, losses, told, missed, badOrder, refused,
                 publishing>>

Allow ==
  /\ denied
  /\ denied' = FALSE
  /\ UNCHANGED <<lifecycle, live, st, dl, cur, q, losses, told, missed, badOrder, refused,
                 publishing>>

\* The Broker hears the refusal: natsbroker.Broker.refuse and redis/broker's Broker.refuse.
Refuse ==
  /\ runSt = "running" /\ denied
  /\ RefuseFails => Quiet
  /\ live' = FALSE
  /\ refused' = TRUE
  /\ st' = IF RefuseFails THEN FailOpen ELSE st
  /\ UNCHANGED <<lifecycle, dl, cur, q, losses, told, missed, badOrder, denied, publishing>>

CtxEnds ==
  /\ ~ctxDone
  /\ ctxDone' = TRUE
  /\ UNCHANGED <<runSt, closeSt, closed, live, st, dl, cur, q, losses, told, missed, badOrder,
                 denied, refused, publishing>>

\* Broker.Close, first half: the Broker is marked closed and Run is told to end.
Close ==
  /\ closeSt = "none"
  /\ closeSt' = "called"
  /\ closed' = TRUE
  /\ UNCHANGED <<runSt, ctxDone, live, st, dl, cur, q, losses, told, missed, badOrder, denied,
                 refused, publishing>>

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
  /\ UNCHANGED <<closeSt, ctxDone, dl, cur, q, losses, told, missed, badOrder, denied, refused,
                 publishing>>

\* Broker.Close, second half: after Run returned (or never started) what is left is ended.
CloseReturns ==
  /\ closeSt = "called" /\ runSt # "running"
  /\ FailWaitsForDeliver => Quiet
  /\ closeSt' = "returned"
  /\ st' = FailOpen
  /\ UNCHANGED <<runSt, ctxDone, closed, live, dl, cur, q, losses, told, missed, badOrder, denied,
                 refused, publishing>>

others == <<lifecycle, live, st, dl, cur, q, losses, told, missed, badOrder, denied, refused>>

\* natsbroker's Broker.Publish: the message is written.
Send ==
  /\ Publishing /\ pub = "none"
  /\ pub' = "sent"
  /\ forbidden' \in BOOLEAN
  /\ UNCHANGED <<others, read, handled, awaited, await>>

\* The client's reader reads the server's answers in order: a refusal before the PONG.
Answer ==
  /\ pub = "sent"
  /\ pub' = "answered"
  /\ read' = IF forbidden THEN 1 ELSE 0
  /\ UNCHANGED <<others, forbidden, handled, awaited, await>>

\* A message written after the round's PING is refused too: the reader reads it after the PONG.
Later ==
  /\ pub = "answered" /\ read < 2
  /\ read' = read + 1
  /\ UNCHANGED <<others, pub, forbidden, handled, awaited, await>>

\* The client's error handler runs, on a goroutine of its own: natsbroker's noteRefused.
Handle ==
  /\ handled < read
  /\ handled' = handled + 1
  /\ await' = IF await = "waiting" /\ handled' = awaited THEN "given" ELSE await
  /\ UNCHANGED <<others, pub, forbidden, read, awaited>>

\* natsbroker's awaitReport reads the client's last error and, in the same step, waits for it.
ReadLast ==
  /\ pub = "answered" /\ await = "none" /\ read > 0
  /\ awaited' = read
  /\ await' = IF ~AwaitUnderLock THEN "read" ELSE IF handled = read THEN "given" ELSE "waiting"
  /\ UNCHANGED <<others, pub, forbidden, read, handled>>

\* Without the lock, the wait begins a step after the read.
Register ==
  /\ await = "read"
  /\ await' = IF handled = awaited THEN "given" ELSE "waiting"
  /\ UNCHANGED <<others, pub, forbidden, read, handled, awaited>>

\* natsbroker's runRounds and the Publish waiting on the round. A round that reads no refusal in
\* the client's last error waits for nothing.
Confirm ==
  /\ pub = "answered"
  /\ AwaitReport => ((read = 0 /\ await = "none") \/ await = "given")
  /\ pub' = IF forbidden /\ handled > 0 THEN "refused" ELSE "ok"
  /\ UNCHANGED <<others, forbidden, read, handled, awaited, await>>

Next ==
  \/ RunStart \/ Connect \/ Drop \/ CtxEnds \/ Close \/ Return \/ CloseReturns
  \/ Deny \/ Allow \/ Refuse
  \/ Send \/ Answer \/ Later \/ Handle \/ ReadLast \/ Register \/ Confirm
  \/ \E s \in Subs : Subscribe(s) \/ Arrive(s) \/ Gap(s) \/ DeliverStart(s) \/ DeliverEnd(s)
  \/ UNCHANGED vars

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ runSt \in {"idle", "running", "returned"}
  /\ closeSt \in {"none", "called", "returned"}
  /\ ctxDone \in BOOLEAN /\ closed \in BOOLEAN /\ live \in BOOLEAN /\ badOrder \in BOOLEAN
  /\ st \in [Subs -> {"none", "open", "failed"}]
  /\ dl \in [Subs -> BOOLEAN]
  /\ cur \in [Subs -> 0..MaxLosses]
  /\ \A s \in Subs : Len(q[s]) <= MaxMsgs
  /\ losses \in 0..MaxLosses
  /\ told \in [Subs -> 0..MaxLosses]
  /\ missed \in [Subs -> BOOLEAN]
  /\ denied \in BOOLEAN /\ refused \in BOOLEAN
  /\ pub \in {"none", "sent", "answered", "ok", "refused"}
  /\ forbidden \in BOOLEAN /\ read \in 0..2 /\ handled \in 0..2 /\ awaited \in 0..2
  /\ await \in {"none", "read", "waiting", "given"}

FailNeverBesideDeliver == \A s \in Subs : ~(st[s] = "failed" /\ dl[s])

DeliveredBetweenItsGaps == ~badOrder

\* While a Close is under way the subscriptions are its to end.
ReturnedIsClosed ==
  (runSt = "returned" /\ closeSt = "none") => (closed /\ \A s \in Subs : st[s] # "open")

NothingAfterClose == closeSt = "returned" => (~live /\ \A s \in Subs : st[s] # "open")

RefusedHoldsNone == refused => \A s \in Subs : st[s] # "open"

RefusedIsSaid == pub = "ok" => ~forbidden

AReportWaitedForComes == await = "waiting" => handled < awaited

====
