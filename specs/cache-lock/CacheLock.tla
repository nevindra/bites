---- MODULE CacheLock ----
\* The lock of modules/cache (ADR 0105): a key in a Store that every instance shares, taken with
\* Add (set only when no live entry holds the key, one atomic step for the key) and given back with
\* DeleteIf (remove the key only while it holds the token that took it, one atomic step). Time is the
\* app's clock, moved by a host; an entry is live while its end is after now. A Lock that waits is
\* the same Add tried again, so a retry is not a step of its own: an attempt that finds the key held
\* changes nothing.
\*
\* The promises:
\*   Safe             two instances are never inside their leases at once: a lease is the ttl an
\*                    instance was given, and ends at its Release or at the end of the ttl,
\*                    whichever is first
\*   LostIsReported   a Release that answers "ok" removed the lock its own instance held: one that
\*                    lost its lock (the ttl ended, and the key is free or another holds it) hears
\*                    "lost", which the code returns as ErrLockLost
\* The accepted race:
\*   NoTwoWorking     holds only while every holder's work ends inside its ttl; a holder that works
\*                    past its ttl overlaps the next holder (Release then answers ErrLockLost)
EXTENDS Naturals

CONSTANTS
  Instances,         \* the instances that take the lock, model values
  Ttl,               \* the ttl of every Lock, in units of the clock
  MaxT,              \* the clock stops here
  \* Plants: each is TRUE in the code; FALSE brings back the bug it guards.
  AddIsOneStep,      \* Lock acquires with the Store's Add, not a Get and then a Set
  ReleaseChecksOwner \* Release removes the key with DeleteIf of its token, not Delete

None == 0

VARIABLES
  now,            \* the app's clock
  holder,         \* the instance whose token the key holds, or None
  endAt,          \* the end of the entry; meaningful while holder # None
  lease,          \* lease[i]: the end of the lease instance i holds, 0 for none
  result,         \* result[i]: what Release answered instance i: "none", "ok" or "lost"
  heldAtRelease,  \* heldAtRelease[i]: i's token was in the live entry when it released (history)
  pc              \* pc[i]: "idle", "looked" (saw a free key, Add not atomic), "holding", "done"

vars == <<now, holder, endAt, lease, result, heldAtRelease, pc>>

Live == holder # None /\ endAt > now

Init ==
  /\ now = 0 /\ holder = None /\ endAt = 0
  /\ lease = [i \in Instances |-> 0] /\ result = [i \in Instances |-> "none"]
  /\ heldAtRelease = [i \in Instances |-> FALSE] /\ pc = [i \in Instances |-> "idle"]

Tick == /\ now < MaxT /\ now' = now + 1 /\ UNCHANGED <<holder, endAt, lease, result, heldAtRelease, pc>>

Take(i) ==
  /\ holder' = i /\ endAt' = now + Ttl
  /\ lease' = [lease EXCEPT ![i] = now + Ttl]
  /\ pc' = [pc EXCEPT ![i] = "holding"]
  /\ UNCHANGED <<now, result, heldAtRelease>>

\* Store.Add: one step that looks at the key and writes it.
Add(i) == /\ AddIsOneStep /\ pc[i] = "idle" /\ ~Live /\ Take(i)

\* Without Add: a read of the key, and later a write of it that does not look again.
Look(i) == /\ ~AddIsOneStep /\ pc[i] = "idle" /\ ~Live
           /\ pc' = [pc EXCEPT ![i] = "looked"]
           /\ UNCHANGED <<now, holder, endAt, lease, result, heldAtRelease>>
Write(i) == /\ ~AddIsOneStep /\ pc[i] = "looked" /\ Take(i)

\* Lock.Release: DeleteIf removes a live entry holding the token; without the check, Delete removes
\* whatever live entry the key holds. The answer is whether the Store removed a live entry.
Release(i) ==
  /\ pc[i] = "holding"
  /\ IF ReleaseChecksOwner
       THEN IF holder = i /\ Live THEN holder' = None /\ endAt' = 0 ELSE UNCHANGED <<holder, endAt>>
       ELSE holder' = None /\ endAt' = 0
  /\ result' = [result EXCEPT ![i] =
       IF ReleaseChecksOwner
         THEN IF holder = i /\ Live THEN "ok" ELSE "lost"
         ELSE IF Live THEN "ok" ELSE "lost"]
  /\ heldAtRelease' = [heldAtRelease EXCEPT ![i] = (holder = i /\ Live)]
  /\ lease' = [lease EXCEPT ![i] = 0]
  /\ pc' = [pc EXCEPT ![i] = "done"]
  /\ UNCHANGED now

Next == Tick \/ \E i \in Instances : Add(i) \/ Look(i) \/ Write(i) \/ Release(i)

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ now \in 0..MaxT /\ holder \in {None} \cup Instances /\ endAt \in 0..(MaxT + Ttl)
  /\ lease \in [Instances -> 0..(MaxT + Ttl)]
  /\ result \in [Instances -> {"none", "ok", "lost"}]
  /\ heldAtRelease \in [Instances -> BOOLEAN]
  /\ pc \in [Instances -> {"idle", "looked", "holding", "done"}]

InLease(i) == lease[i] > now

Safe == \A i, j \in Instances : i # j => ~(InLease(i) /\ InLease(j))

LostIsReported == \A i \in Instances : result[i] = "ok" => heldAtRelease[i]

NoTwoWorking == \A i, j \in Instances : i # j => ~(pc[i] = "holding" /\ pc[j] = "holding")
====
