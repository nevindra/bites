---- MODULE ConcurrencyLimiter ----
\* A ConcurrencyLimiter (ADR 0091): at most Limit requests run behind it, the next Backlog wait in
\* arrival order for at most MaxWait, and every other request is refused at once. The running
\* count and the waiting count share one atomic word (state), the list of waiters changes only
\* under the mutex (lock), and a waiter is an object the limiter pools with its channel and its
\* timer, so a timer that fires late meets whatever request the object serves next unless finish
\* keeps it out of the pool.
\*
\* A request goes through serve, tryAcquire and wait, and a running request through release. The
\* steps are the places where another actor can run: the lock-free steps (ArriveFast, the fast
\* Release) run beside a request that holds the lock, and Read, Push and Recheck are three steps
\* of one locked section because the state word moves between them.
\*
\* The promises:
\*   NeverOverLimit          no more than Limit requests run
\*   SlotsAccounted          the running count is the number of requests that hold a slot
\*   NoSlotKeptByTheEnded    a request that ended holds no slot: none is lost
\*   NoFreeSlotWhileWaiting  a slot is never free while a request waits and nobody holds the lock
\*   QueueBounded            no more than Backlog wait
\*   QueueIsTheWaiting       the list holds the requests that wait and no other
\*   DrainEmptiesQueue       once Shutdown has drained the limiter nobody waits
\*   TokenBound              a waiter's channel holds at most one token, so a send never blocks
\*   NoStaleTimer            a waiter is timed out only by the timer of the request it serves
\*   NoSpuriousWake          a request leaves the backlog as "left" only when its context ended
\*   NoRunForTheGone         a slot handed to a request whose context ended is handed on
\*   Ends                    a request that arrived runs or ends, even if no slot ever frees
EXTENDS Naturals, Sequences, FiniteSets

CONSTANTS
  Requests,   \* the requests, model values
  Waiters,    \* the waiter objects: as many as there are requests, since a request joins once
  Limit,      \* ConcurrencyOptions.Limit
  Backlog,    \* ConcurrencyOptions.Backlog
  \* Plants: each is TRUE in the code, and FALSE brings back the bug its guard keeps out.
  LimitGuard,          \* tryAcquire takes a slot only below Limit
  BacklogGuard,        \* wait refuses a request when Backlog are waiting
  DrainRefuses,        \* wait refuses a request that would wait once the limiter drains
  HandOver,            \* release with a waiter hands the slot to the head under the lock
  RecheckAfterPush,    \* wait takes a joined waiter back out when a slot freed before the push
  LeaveUnlinks,        \* a request whose context ended takes its waiter out of the list
  HandOnWhenCancelled, \* a slot handed over as the context ends is handed on
  ExpireChecksState,   \* the timer's callback does nothing when the waiter is not waiting
  PoolGuard,           \* finish keeps a waiter whose timer may still fire out of the pool
  DrainToken,          \* finish empties the channel of a waiter it gives back to the pool
  DrainWakes,          \* drain tells every waiting request to go
  ArmsTimer            \* wait arms the waiter's timer for MaxWait

None == "none"

VARIABLES
  phase,      \* phase[r]: where the request is in serve, wait and release
  slot,       \* slot[r]: TRUE while r holds a slot, the model's own record of who holds one
  cancelled,  \* cancelled[r]: r's context is done
  outcome,    \* outcome[r]: what wait decided under the lock, "run" or "end"
  running,    \* the low half of state
  waiting,    \* the high half of state
  queue,      \* the list, request by request, head first
  lock,       \* the request that holds mu inside wait, or None
  draining,   \* limiter.draining
  wst,        \* wst[w]: the waiter's state, or fresh, pooled or retired
  occ,        \* occ[w]: the request the waiter serves, or None
  armed,      \* armed[w]: the request whose timer is set on w and has not fired, or None
  cb,         \* cb[w]: the requests whose timer fired and whose expire has not run
  tok,        \* tok[w]: the tokens in the waiter's channel
  faults,     \* sticky: a rule broken, named for the promise that reports it
  queued, waited, shedFull, shedWait, shedDrain, left   \* ConcurrencyStats

vars == <<phase, slot, cancelled, outcome, running, waiting, queue, lock, draining,
          wst, occ, armed, cb, tok, faults, queued, waited, shedFull, shedWait, shedDrain, left>>

Init ==
  /\ phase = [r \in Requests |-> "new"]
  /\ slot = [r \in Requests |-> FALSE]
  /\ cancelled = [r \in Requests |-> FALSE]
  /\ outcome = [r \in Requests |-> "none"]
  /\ running = 0 /\ waiting = 0 /\ queue = <<>>
  /\ lock = None /\ draining = FALSE
  /\ wst = [w \in Waiters |-> "fresh"]
  /\ occ = [w \in Waiters |-> None]
  /\ armed = [w \in Waiters |-> None]
  /\ cb = [w \in Waiters |-> {}]
  /\ tok = [w \in Waiters |-> 0]
  /\ faults = {}
  /\ queued = 0 /\ waited = 0 /\ shedFull = 0 /\ shedWait = 0 /\ shedDrain = 0 /\ left = 0

SetPhase(r, p) == phase' = [phase EXCEPT ![r] = p]

Without(x) == SelectSeq(queue, LAMBDA y : y # x)

\* handOnLocked, called by giver, who holds a slot: it goes to the first waiter, or is freed. tk is
\* what the waiters' channels hold before this step.
HandOn(giver, tk) ==
  IF queue # <<>>
    THEN LET h == Head(queue) IN
      /\ queue' = Tail(queue)
      /\ waiting' = waiting - 1
      /\ running' = running
      /\ slot' = [slot EXCEPT ![h] = TRUE, ![giver] = FALSE]
      /\ wst' = [w \in Waiters |-> IF occ[w] = h /\ wst[w] = "waiting" THEN "granted" ELSE wst[w]]
      /\ tok' = [w \in Waiters |-> IF occ[w] = h /\ wst[w] = "waiting" THEN tk[w] + 1 ELSE tk[w]]
    ELSE
      /\ running' = running - 1
      /\ slot' = [slot EXCEPT ![giver] = FALSE]
      /\ tok' = tk
      /\ UNCHANGED <<queue, waiting, wst>>

\* tryAcquire succeeds: nobody waits and a slot is free.
ArriveFast(r) ==
  /\ phase[r] = "new"
  /\ waiting = 0 /\ (~LimitGuard \/ running < Limit)
  /\ running' = running + 1
  /\ slot' = [slot EXCEPT ![r] = TRUE]
  /\ SetPhase(r, "running")
  /\ UNCHANGED <<cancelled, outcome, waiting, queue, lock, draining, wst, occ, armed, cb, tok,
                 faults, queued, waited, shedFull, shedWait, shedDrain, left>>

\* tryAcquire fails and serve takes the lock.
ArriveSlow(r) ==
  /\ phase[r] = "new"
  /\ ~(waiting = 0 /\ (~LimitGuard \/ running < Limit))
  /\ SetPhase(r, "contend")
  /\ UNCHANGED <<slot, cancelled, outcome, running, waiting, queue, lock, draining, wst, occ, armed,
                 cb, tok, faults, queued, waited, shedFull, shedWait, shedDrain, left>>

Lock(r) ==
  /\ phase[r] = "contend" /\ lock = None
  /\ lock' = r
  /\ SetPhase(r, "scan")
  /\ UNCHANGED <<slot, cancelled, outcome, running, waiting, queue, draining, wst, occ, armed, cb,
                 tok, faults, queued, waited, shedFull, shedWait, shedDrain, left>>

\* The top of wait's loop: one read of state, then take the slot, refuse, or go on to join.
Read(r) ==
  /\ phase[r] = "scan" /\ lock = r
  /\ IF waiting = 0 /\ running < Limit
       THEN \* a slot freed while the caller took the lock
            /\ running' = running + 1
            /\ slot' = [slot EXCEPT ![r] = TRUE]
            /\ lock' = None
            /\ SetPhase(r, "running")
            /\ UNCHANGED <<shedFull, shedDrain>>
       ELSE IF (DrainRefuses /\ draining) \/ (BacklogGuard /\ waiting >= Backlog)
         THEN \* refused at once
              /\ IF DrainRefuses /\ draining
                   THEN /\ shedDrain' = shedDrain + 1 /\ UNCHANGED shedFull
                   ELSE /\ shedFull' = shedFull + 1 /\ UNCHANGED shedDrain
              /\ lock' = None
              /\ SetPhase(r, "done")
              /\ UNCHANGED <<running, slot>>
         ELSE \* no slot and room to wait
              /\ SetPhase(r, "topush")
              /\ UNCHANGED <<running, slot, lock, shedFull, shedDrain>>
  /\ UNCHANGED <<cancelled, outcome, waiting, queue, draining, wst, occ, armed, cb, tok, faults,
                 queued, waited, shedWait, left>>

\* getWaiter and push: the waiter joins the list, and the waiting half of state counts it.
Push(r) ==
  /\ phase[r] = "topush" /\ lock = r
  /\ \E w \in Waiters :
       /\ wst[w] \in {"fresh", "pooled"}
       /\ wst' = [wst EXCEPT ![w] = "waiting"]
       /\ occ' = [occ EXCEPT ![w] = r]
  /\ queue' = Append(queue, r)
  /\ waiting' = waiting + 1
  /\ SetPhase(r, "pushed")
  /\ UNCHANGED <<slot, cancelled, outcome, running, lock, draining, armed, cb, tok, faults, queued,
                 waited, shedFull, shedWait, shedDrain, left>>

\* The read after the push: a slot that freed between the first read and the push was handed to
\* nobody, so the waiter goes back out and wait looks again.
Recheck(r) ==
  /\ phase[r] = "pushed" /\ lock = r
  /\ IF RecheckAfterPush /\ running < Limit
       THEN /\ queue' = SelectSeq(queue, LAMBDA x : x # r)
            /\ waiting' = waiting - 1
            /\ wst' = [w \in Waiters |-> IF occ[w] = r THEN "pooled" ELSE wst[w]]
            /\ occ' = [w \in Waiters |-> IF occ[w] = r THEN None ELSE occ[w]]
            /\ SetPhase(r, "scan")
            /\ UNCHANGED <<lock, queued>>
       ELSE /\ queued' = queued + 1
            /\ lock' = None
            /\ SetPhase(r, "arming")
            /\ UNCHANGED <<queue, waiting, wst, occ>>
  /\ UNCHANGED <<slot, cancelled, outcome, running, draining, armed, cb, tok, faults, waited,
                 shedFull, shedWait, shedDrain, left>>

\* w.arm, outside the lock: the timer is set on the waiter's own timer, which may be reset in place.
Arm(r) ==
  /\ phase[r] = "arming"
  /\ armed' = [w \in Waiters |-> IF occ[w] = r THEN r ELSE armed[w]]
  /\ SetPhase(r, "queued")
  /\ UNCHANGED <<slot, cancelled, outcome, running, waiting, queue, lock, draining, wst, occ, cb,
                 tok, faults, queued, waited, shedFull, shedWait, shedDrain, left>>

\* The request's context ends while it waits.
Cancel(r) ==
  /\ phase[r] \in {"arming", "queued"} /\ ~cancelled[r]
  /\ cancelled' = [cancelled EXCEPT ![r] = TRUE]
  /\ UNCHANGED <<phase, slot, outcome, running, waiting, queue, lock, draining, wst, occ, armed, cb,
                 tok, faults, queued, waited, shedFull, shedWait, shedDrain, left>>

\* The select returns, on the channel or on the context, and wait takes the lock to read the
\* waiter's state.
Resume(r) ==
  /\ phase[r] = "queued" /\ lock = None
  /\ \E w \in Waiters : occ[w] = r /\
       \E viaTok \in BOOLEAN :
         /\ IF viaTok THEN tok[w] > 0 ELSE cancelled[r]
         /\ LET st == wst[w]
                tk == IF viaTok THEN [tok EXCEPT ![w] = tok[w] - 1] ELSE tok
            IN
            \/ \* a slot came as the request ended: hand it on rather than run the request
               /\ st = "granted" /\ cancelled[r] /\ HandOnWhenCancelled
               /\ HandOn(r, tk)
               /\ left' = left + 1
               /\ outcome' = [outcome EXCEPT ![r] = "end"]
               /\ UNCHANGED <<waited, faults>>
            \/ \* the context ended first: leave the list
               /\ st = "waiting"
               /\ queue' = IF LeaveUnlinks THEN Without(r) ELSE queue
               /\ waiting' = IF LeaveUnlinks THEN waiting - 1 ELSE waiting
               /\ wst' = [wst EXCEPT ![w] = "gone"]
               /\ tok' = tk
               /\ left' = left + 1
               /\ outcome' = [outcome EXCEPT ![r] = "end"]
               /\ faults' = IF cancelled[r] THEN faults ELSE faults \cup {"spurious"}
               /\ UNCHANGED <<running, slot, waited>>
            \/ \* the slot is the request's: it runs
               /\ st = "granted" /\ ~(cancelled[r] /\ HandOnWhenCancelled)
               /\ waited' = waited + 1
               /\ outcome' = [outcome EXCEPT ![r] = "run"]
               /\ faults' = IF cancelled[r] THEN faults \cup {"ranCancelled"} ELSE faults
               /\ tok' = tk
               /\ UNCHANGED <<running, waiting, queue, slot, wst, left>>
            \/ \* timed out or drained: the answer is the refusal that was counted when it was woken
               /\ st \in {"timedout", "drained", "gone", "retired", "pooled", "fresh"}
               /\ outcome' = [outcome EXCEPT ![r] = "end"]
               /\ tok' = tk
               /\ UNCHANGED <<running, waiting, queue, slot, wst, left, waited, faults>>
  /\ SetPhase(r, "finishing")
  /\ UNCHANGED <<cancelled, lock, draining, occ, armed, cb, queued, shedFull, shedWait, shedDrain>>

\* finish: the waiter goes back to the pool when no callback of its timer can still reach it.
Finish(r) ==
  /\ phase[r] = "finishing"
  /\ \E w \in Waiters : occ[w] = r /\
       LET stop == armed[w] # None
           pooled == ~PoolGuard \/ stop \/ wst[w] = "timedout"
       IN /\ armed' = [armed EXCEPT ![w] = None]
          /\ wst' = [wst EXCEPT ![w] = IF pooled THEN "pooled" ELSE "retired"]
          /\ occ' = [occ EXCEPT ![w] = None]
          /\ tok' = [tok EXCEPT ![w] = IF pooled /\ DrainToken THEN 0 ELSE tok[w]]
  /\ SetPhase(r, IF outcome[r] = "run" THEN "running" ELSE "done")
  /\ UNCHANGED <<slot, cancelled, outcome, running, waiting, queue, lock, draining, cb, faults,
                 queued, waited, shedFull, shedWait, shedDrain, left>>

\* release: with nobody waiting the slot is given back with one compare-and-swap, and otherwise
\* the caller leaves the loop to take the lock and hand the slot on.
Release(r) ==
  /\ phase[r] = "running"
  /\ IF waiting = 0 \/ ~HandOver
       THEN /\ running' = running - 1
            /\ slot' = [slot EXCEPT ![r] = FALSE]
            /\ SetPhase(r, "done")
       ELSE /\ SetPhase(r, "relslow")
            /\ UNCHANGED <<running, slot>>
  /\ UNCHANGED <<cancelled, outcome, waiting, queue, lock, draining, wst, occ, armed, cb, tok,
                 faults, queued, waited, shedFull, shedWait, shedDrain, left>>

ReleaseSlow(r) ==
  /\ phase[r] = "relslow" /\ lock = None
  /\ HandOn(r, tok)
  /\ SetPhase(r, "done")
  /\ UNCHANGED <<cancelled, outcome, lock, draining, occ, armed, cb, faults, queued, waited,
                 shedFull, shedWait, shedDrain, left>>

\* The waiter's MaxWait passes.
Fire(w) ==
  /\ armed[w] # None /\ ArmsTimer
  /\ cb' = [cb EXCEPT ![w] = cb[w] \cup {armed[w]}]
  /\ armed' = [armed EXCEPT ![w] = None]
  /\ UNCHANGED <<phase, slot, cancelled, outcome, running, waiting, queue, lock, draining, wst, occ,
                 tok, faults, queued, waited, shedFull, shedWait, shedDrain, left>>

\* expire, the timer's callback, for the timer that request r set: it takes the lock and, if the
\* waiter is still waiting, takes it out of the list and wakes it.
Expire(w, r) ==
  /\ r \in cb[w] /\ lock = None
  /\ cb' = [cb EXCEPT ![w] = cb[w] \ {r}]
  /\ IF wst[w] = "waiting" \/ (~ExpireChecksState /\ occ[w] # None)
       THEN /\ queue' = Without(occ[w])
            /\ waiting' = waiting - (Len(queue) - Len(Without(occ[w])))
            /\ wst' = [wst EXCEPT ![w] = "timedout"]
            /\ tok' = [tok EXCEPT ![w] = tok[w] + 1]
            /\ shedWait' = shedWait + 1
            /\ faults' = IF occ[w] # r THEN faults \cup {"stale"} ELSE faults
       ELSE UNCHANGED <<queue, waiting, wst, tok, shedWait, faults>>
  /\ UNCHANGED <<phase, slot, cancelled, outcome, running, lock, draining, occ, armed, queued, waited,
                 shedFull, shedDrain, left>>

\* drain, as Shutdown starts: every waiting request is told to go, and one that would have to wait
\* from now on is refused.
Drain ==
  /\ lock = None /\ ~draining
  /\ draining' = TRUE
  /\ IF DrainWakes
       THEN /\ queue' = <<>>
            /\ waiting' = 0
            /\ wst' = [w \in Waiters |-> IF wst[w] = "waiting" THEN "drained" ELSE wst[w]]
            /\ tok' = [w \in Waiters |-> IF wst[w] = "waiting" THEN tok[w] + 1 ELSE tok[w]]
            /\ shedDrain' = shedDrain + Len(queue)
       ELSE UNCHANGED <<queue, waiting, wst, tok, shedDrain>>
  /\ UNCHANGED <<phase, slot, cancelled, outcome, running, lock, occ, armed, cb, faults, queued,
                 waited, shedFull, shedWait, left>>

Next ==
  \/ \E r \in Requests : ArriveFast(r) \/ ArriveSlow(r) \/ Cancel(r) \/ Release(r)
  \/ \E r \in Requests : Lock(r) \/ Read(r) \/ Push(r) \/ Recheck(r) \/ Arm(r) \/ Resume(r)
                         \/ Finish(r) \/ ReleaseSlow(r)
  \/ \E w \in Waiters : Fire(w) \/ \E r \in Requests : Expire(w, r)
  \/ Drain

\* A running request may never return, a request may never arrive or be cancelled, and the app may
\* never shut down: only the limiter's own steps are fair, so a waiter must end by its timer.
Fairness ==
  /\ \A r \in Requests : /\ WF_vars(Lock(r)) /\ WF_vars(Read(r)) /\ WF_vars(Push(r))
                         /\ WF_vars(Recheck(r)) /\ WF_vars(Arm(r)) /\ WF_vars(Resume(r))
                         /\ WF_vars(Finish(r)) /\ WF_vars(ReleaseSlow(r))
  /\ \A w \in Waiters : WF_vars(Fire(w)) /\ \A r \in Requests : WF_vars(Expire(w, r))

Spec == Init /\ [][Next]_vars /\ Fairness

InQueue == {queue[i] : i \in 1..Len(queue)}
Holders == {r \in Requests : slot[r]}

TypeOK ==
  /\ phase \in [Requests -> {"new", "contend", "scan", "topush", "pushed", "arming", "queued",
                             "finishing", "running", "relslow", "done"}]
  /\ slot \in [Requests -> BOOLEAN]
  /\ cancelled \in [Requests -> BOOLEAN]
  /\ outcome \in [Requests -> {"none", "run", "end"}]
  /\ running \in 0..Cardinality(Requests) /\ waiting \in 0..Cardinality(Requests)
  /\ queue \in Seq(Requests)
  /\ lock \in Requests \cup {None}
  /\ draining \in BOOLEAN
  /\ wst \in [Waiters -> {"fresh", "pooled", "waiting", "granted", "timedout", "drained", "gone", "retired"}]
  /\ occ \in [Waiters -> Requests \cup {None}]
  /\ armed \in [Waiters -> Requests \cup {None}]
  /\ cb \in [Waiters -> SUBSET Requests]
  /\ tok \in [Waiters -> 0..2]
  /\ faults \subseteq {"stale", "spurious", "ranCancelled"}

NeverOverLimit == running <= Limit /\ Cardinality(Holders) <= Limit

SlotsAccounted == running = Cardinality(Holders)

NoSlotKeptByTheEnded == \A r \in Requests : phase[r] = "done" => ~slot[r]

NoFreeSlotWhileWaiting == lock = None => (waiting > 0 => running >= Limit)

QueueBounded == waiting <= Backlog /\ Len(queue) <= Backlog

QueueIsTheWaiting == /\ waiting = Len(queue)
                     /\ \A r \in InQueue : phase[r] \in {"pushed", "arming", "queued"}

DrainEmptiesQueue == draining => queue = <<>>

TokenBound == \A w \in Waiters : tok[w] <= 1

NoStaleTimer == "stale" \notin faults

NoSpuriousWake == "spurious" \notin faults

NoRunForTheGone == "ranCancelled" \notin faults

Ends == \A r \in Requests :
  (phase[r] \notin {"new", "running", "done"}) ~> (phase[r] \in {"running", "done"})

====
