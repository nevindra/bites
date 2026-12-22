---- MODULE CacheLock ----
\* The lock of bites/cache (ADR 0105): a key in a Store that every instance shares, taken with
\* Add (set only when no live entry holds the key, one atomic step for the key) and given back with
\* DeleteIf (remove the key only while it holds the token that took it, one atomic step), and extended
\* with ExtendIf (move the end of the key to ttl from now only while its live entry holds the token,
\* one atomic step). Time is the app's clock, moved by a host; an entry is live while its end is
\* after now. A Lock that waits is the same Add tried again, so a retry is not a step of its own: an
\* attempt that finds the key held changes nothing. A Remember with Exclusive is this lock taken as
\* TryLock does (it does not wait) and the ttl ComputeTimeout, so it adds no step of its own.
\*
\* A call may reach the Store twice: a client sends a command again when its reply is lost (go-redis
\* does), so the first run of an Add or a DeleteIf changes the key and the instance hears the answer
\* of the second, any number of steps of the others later. redis/cache keeps the number of the call
\* that changed the key, so the second run answers as the first.
\*
\* The promises:
\*   Safe             two instances are never inside their leases at once: a lease is the ttl an
\*                    instance was given, moved by each Extend that answers "ok", and ends at its
\*                    Release, at an Extend that answers "lost", or at the end of the ttl, whichever
\*                    is first
\*   LostIsReported   a Release that answers "ok" removed the lock its own instance held: one that
\*                    lost its lock (the ttl ended, and the key is free or another holds it) hears
\*                    "lost", which the code returns as ErrLockLost
\*   ExtendIsReported an Extend that answers "ok" was made while its own instance held the live
\*                    lock: one whose ttl ran out hears "lost" (ErrLockLost), even when no other
\*                    instance took the key in between, so a lapse is never hidden by a revival
\*   NoOrphan         an instance told it did not get the lock does not hold it: an Add whose first
\*                    run took the key never answers that another has it
\*   ReleaseIsAnswered a Release that removed its own live lock does not hear "lost", unless another
\*                    instance's Release removed the key before the second run came
\* The accepted race:
\*   NoTwoWorking     holds only while every holder's work ends inside its ttl; a holder that works
\*                    past its ttl overlaps the next holder (Release then answers ErrLockLost)
\*   NeverForgotten   holds only while no other instance takes and releases the key between the two
\*                    runs of a DeleteIf: the key holds one call's number
EXTENDS Naturals

CONSTANTS
  Instances,         \* the instances that take the lock, model values
  Ttl,               \* the ttl of every Lock, in units of the clock
  MaxT,              \* the clock stops here
  \* Plants: each is TRUE in the code; FALSE brings back the bug it guards.
  AddIsOneStep,       \* Lock acquires with the Store's Add, not a Get and then a Set
  ReleaseChecksOwner, \* Release removes the key with DeleteIf of its token, not Delete
  ExtendChecksOwner,  \* ExtendIf moves the end only of an entry holding the caller's token
  ExtendChecksLive,   \* ExtendIf moves the end only of a live entry, never one that ended
  AddKnowsItsCall,    \* an Add run a second time answers that it took the key when it did
  DeleteKnowsItsCall  \* a DeleteIf run a second time answers that it removed the key when it did

None == 0

VARIABLES
  now,            \* the app's clock
  holder,         \* the instance whose token the key holds, or None
  endAt,          \* the end of the entry; meaningful while holder # None
  lease,          \* lease[i]: the end of the lease instance i holds, 0 for none
  result,         \* result[i]: what Release answered instance i: "none", "ok" or "lost"
  heldAtRelease,  \* heldAtRelease[i]: i's token was in the live entry when it released (history)
  extended,       \* extended[i]: what i's last Extend answered: "none", "ok" or "lost"
  heldAtExtend,   \* heldAtExtend[i]: i's token was in the live entry at its last Extend (history)
  pc,             \* pc[i]: "idle", "looked" (saw a free key, Add not atomic), "addLost" and
                  \* "releaseLost" (the Store ran the call and the reply was lost), "holding", "done"
  removedBy,      \* the instance whose DeleteIf last removed the key, or None
  overtaken       \* overtaken[i]: another's Release removed the key after i's did (history)

vars == <<now, holder, endAt, lease, result, heldAtRelease, extended, heldAtExtend, pc, removedBy, overtaken>>

Live == holder # None /\ endAt > now

Init ==
  /\ now = 0 /\ holder = None /\ endAt = 0
  /\ lease = [i \in Instances |-> 0] /\ result = [i \in Instances |-> "none"]
  /\ heldAtRelease = [i \in Instances |-> FALSE] /\ pc = [i \in Instances |-> "idle"]
  /\ extended = [i \in Instances |-> "none"] /\ heldAtExtend = [i \in Instances |-> FALSE]
  /\ removedBy = None /\ overtaken = [i \in Instances |-> FALSE]

Tick == /\ now < MaxT /\ now' = now + 1
        /\ UNCHANGED <<holder, endAt, lease, result, heldAtRelease, extended, heldAtExtend, pc,
                       removedBy, overtaken>>

Take(i) ==
  /\ holder' = i /\ endAt' = now + Ttl
  /\ lease' = [lease EXCEPT ![i] = now + Ttl]
  /\ pc' = [pc EXCEPT ![i] = "holding"]
  /\ UNCHANGED <<now, result, heldAtRelease, extended, heldAtExtend, removedBy, overtaken>>

\* Store.Add: one step that looks at the key and writes it.
Add(i) == /\ AddIsOneStep /\ pc[i] = "idle" /\ ~Live /\ Take(i)

\* Without Add: a read of the key, and later a write of it that does not look again.
Look(i) == /\ ~AddIsOneStep /\ pc[i] = "idle" /\ ~Live
           /\ pc' = [pc EXCEPT ![i] = "looked"]
           /\ UNCHANGED <<now, holder, endAt, lease, result, heldAtRelease, extended, heldAtExtend,
                          removedBy, overtaken>>
Write(i) == /\ ~AddIsOneStep /\ pc[i] = "looked" /\ Take(i)

\* The first run of an Add whose reply is lost: the key is taken and the instance has not heard.
AddLost(i) ==
  /\ AddIsOneStep /\ pc[i] = "idle" /\ ~Live
  /\ holder' = i /\ endAt' = now + Ttl /\ pc' = [pc EXCEPT ![i] = "addLost"]
  /\ UNCHANGED <<now, lease, result, heldAtRelease, extended, heldAtExtend, removedBy, overtaken>>

\* The same Add run again. It takes a key that is free by now; a live entry it made itself is
\* answered as taken, with the end the first run gave it, only when the Store knows the call.
AddAgain(i) ==
  /\ pc[i] = "addLost"
  /\ IF ~Live
       THEN Take(i)
       ELSE /\ IF AddKnowsItsCall /\ holder = i
                 THEN lease' = [lease EXCEPT ![i] = endAt] /\ pc' = [pc EXCEPT ![i] = "holding"]
                 ELSE pc' = [pc EXCEPT ![i] = "done"] /\ UNCHANGED lease
            /\ UNCHANGED <<now, holder, endAt, result, heldAtRelease, extended, heldAtExtend,
                           removedBy, overtaken>>

\* What a DeleteIf of i's token does to the key, and whether it removed a live entry.
Holds(i) == holder = i /\ Live
Remove(i) ==
  IF Holds(i)
    THEN /\ holder' = None /\ endAt' = 0 /\ removedBy' = i
         /\ overtaken' = [j \in Instances |-> overtaken[j] \/ (j # i /\ pc[j] = "releaseLost")]
    ELSE UNCHANGED <<holder, endAt, removedBy, overtaken>>

\* The first run of a DeleteIf whose reply is lost. The holder's work has ended, so its lease has.
ReleaseLost(i) ==
  /\ ReleaseChecksOwner /\ pc[i] = "holding" /\ Remove(i)
  /\ heldAtRelease' = [heldAtRelease EXCEPT ![i] = Holds(i)]
  /\ lease' = [lease EXCEPT ![i] = 0]
  /\ pc' = [pc EXCEPT ![i] = "releaseLost"]
  /\ UNCHANGED <<now, result, extended, heldAtExtend>>

ReleaseAgain(i) ==
  /\ pc[i] = "releaseLost"
  /\ LET done == DeleteKnowsItsCall /\ removedBy = i
     IN /\ IF done THEN UNCHANGED <<holder, endAt, removedBy, overtaken>> ELSE Remove(i)
        /\ result' = [result EXCEPT ![i] = IF done \/ Holds(i) THEN "ok" ELSE "lost"]
  /\ pc' = [pc EXCEPT ![i] = "done"]
  /\ UNCHANGED <<now, lease, heldAtRelease, extended, heldAtExtend>>

\* Lock.Release: DeleteIf removes a live entry holding the token; without the check, Delete removes
\* whatever live entry the key holds. The answer is whether the Store removed a live entry.
Release(i) ==
  /\ pc[i] = "holding"
  /\ IF ReleaseChecksOwner
       THEN Remove(i)
       ELSE holder' = None /\ endAt' = 0 /\ UNCHANGED <<removedBy, overtaken>>
  /\ result' = [result EXCEPT ![i] =
       IF ReleaseChecksOwner
         THEN IF holder = i /\ Live THEN "ok" ELSE "lost"
         ELSE IF Live THEN "ok" ELSE "lost"]
  /\ heldAtRelease' = [heldAtRelease EXCEPT ![i] = (holder = i /\ Live)]
  /\ lease' = [lease EXCEPT ![i] = 0]
  /\ pc' = [pc EXCEPT ![i] = "done"]
  /\ UNCHANGED <<now, extended, heldAtExtend>>

\* Lock.Extend: ExtendIf moves the end of the entry to ttl from now while it holds the token and is
\* live, and the holder's lease with it. Without the token check it moves whatever live entry the key
\* holds (the code read the key and wrote it back with a new ttl); without the live check it brings
\* back the holder's own entry after its end. An Extend that answers "lost" ends the work: the
\* caller is told another holder may be doing it now.
Extend(i) ==
  /\ pc[i] = "holding"
  /\ LET hit == /\ holder # None
                /\ (ExtendChecksOwner => holder = i)
                /\ (ExtendChecksLive => endAt > now)
                /\ (~ExtendChecksOwner => endAt > now)
     IN /\ IF hit THEN endAt' = now + Ttl ELSE UNCHANGED endAt
        /\ lease' = [lease EXCEPT ![i] = IF hit THEN now + Ttl ELSE 0]
        /\ extended' = [extended EXCEPT ![i] = IF hit THEN "ok" ELSE "lost"]
        /\ heldAtExtend' = [heldAtExtend EXCEPT ![i] = (holder = i /\ Live)]
        /\ pc' = IF hit THEN pc ELSE [pc EXCEPT ![i] = "done"]
  /\ UNCHANGED <<now, holder, result, heldAtRelease, removedBy, overtaken>>

Next == Tick \/ \E i \in Instances : Add(i) \/ Look(i) \/ Write(i) \/ Release(i) \/ Extend(i)
                                   \/ AddLost(i) \/ AddAgain(i) \/ ReleaseLost(i) \/ ReleaseAgain(i)

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ now \in 0..MaxT /\ holder \in {None} \cup Instances /\ endAt \in 0..(MaxT + Ttl)
  /\ lease \in [Instances -> 0..(MaxT + Ttl)]
  /\ result \in [Instances -> {"none", "ok", "lost"}]
  /\ heldAtRelease \in [Instances -> BOOLEAN]
  /\ extended \in [Instances -> {"none", "ok", "lost"}]
  /\ heldAtExtend \in [Instances -> BOOLEAN]
  /\ pc \in [Instances -> {"idle", "looked", "addLost", "releaseLost", "holding", "done"}]
  /\ removedBy \in {None} \cup Instances
  /\ overtaken \in [Instances -> BOOLEAN]

InLease(i) == lease[i] > now

Safe == \A i, j \in Instances : i # j => ~(InLease(i) /\ InLease(j))

LostIsReported == \A i \in Instances : result[i] = "ok" => heldAtRelease[i]

ExtendIsReported == \A i \in Instances : extended[i] = "ok" => heldAtExtend[i]

NoOrphan == \A i \in Instances : pc[i] = "done" => ~Holds(i)

ReleaseIsAnswered ==
  \A i \in Instances : result[i] = "lost" /\ heldAtRelease[i] => overtaken[i]

NeverForgotten == \A i \in Instances : result[i] = "lost" => ~heldAtRelease[i]

NoTwoWorking == \A i, j \in Instances : i # j => ~(pc[i] = "holding" /\ pc[j] = "holding")
====
