---- MODULE KeyLimit ----
\* The jobs of one concurrency key of a pgjobs kind, claimed by the claim statements of several
\* instances under READ COMMITTED (ADR 0095, "Jobs of one key run at most so many at once"). A claim
\* is a transaction: the lock of the queue, then the claim statement, whose snapshot counts the
\* key's running jobs; its FOR UPDATE SKIP LOCKED passes over a row another claim has taken and not
\* committed, and its outer WHERE state = 'available' passes over one that claim has committed.
\*
\* The promise:
\*   AtMostLimitRunning   no more of the key's jobs run at once than MaxRunningPerKey
EXTENDS Naturals, FiniteSets

CONSTANTS
  Jobs,               \* the key's jobs, model values
  Claimers,           \* the claiming transactions of the instances, model values
  Limit,              \* the kind's MaxRunningPerKey
  SnapshotAfterLock,  \* the lock is a statement of its own before the claim (FALSE: inside it)
  \* Plant: TRUE in the code; FALSE brings back the bug it guards.
  SerializeClaims     \* the claim takes pg_advisory_xact_lock on the queue (queries.claimLock)

None == "none"

VARIABLES
  status,     \* status[j]: "available", "running", "done", as committed
  pending,    \* pending[j]: the claimer whose uncommitted UPDATE took j, or None
  holder,     \* the claimer holding the queue's lock, or None
  phase,      \* phase[c]: "idle", "locked", "snapped", "ready", "took"
  seenRun,    \* seenRun[c]: how many of the key's jobs ran in c's snapshot
  seenAvail   \* seenAvail[c]: the key's available jobs in c's snapshot

vars == <<status, pending, holder, phase, seenRun, seenAvail>>

Running == {j \in Jobs : status[j] = "running"}

Init ==
  /\ status = [j \in Jobs |-> "available"] /\ pending = [j \in Jobs |-> None] /\ holder = None
  /\ phase = [c \in Claimers |-> "idle"] /\ seenRun = [c \in Claimers |-> 0]
  /\ seenAvail = [c \in Claimers |-> {}]

TakeLock(c) ==
  /\ IF SerializeClaims THEN holder = None /\ holder' = c ELSE UNCHANGED holder

TakeSnapshot(c) ==
  /\ seenRun' = [seenRun EXCEPT ![c] = Cardinality(Running)]
  /\ seenAvail' = [seenAvail EXCEPT ![c] = {j \in Jobs : status[j] = "available"}]

\* The first step of a claim: the lock (SnapshotAfterLock) or the claim statement's snapshot.
First(c) ==
  /\ phase[c] = "idle"
  /\ IF SnapshotAfterLock
       THEN TakeLock(c) /\ phase' = [phase EXCEPT ![c] = "locked"] /\ UNCHANGED <<seenRun, seenAvail>>
       ELSE TakeSnapshot(c) /\ phase' = [phase EXCEPT ![c] = "snapped"] /\ UNCHANGED holder
  /\ UNCHANGED <<status, pending>>

\* The second: the snapshot after the lock, or the lock inside the statement after its snapshot.
Second(c) ==
  \/ /\ phase[c] = "locked" /\ TakeSnapshot(c)
     /\ phase' = [phase EXCEPT ![c] = "ready"] /\ UNCHANGED <<status, pending, holder>>
  \/ /\ phase[c] = "snapped" /\ TakeLock(c)
     /\ phase' = [phase EXCEPT ![c] = "ready"] /\ UNCHANGED <<status, pending, seenRun, seenAvail>>

\* The claim takes up to the key's free places, as its snapshot counts them, of the jobs it can lock.
Take(c) ==
  /\ phase[c] = "ready"
  /\ LET free == IF Limit > seenRun[c] THEN Limit - seenRun[c] ELSE 0
         can  == {j \in seenAvail[c] : pending[j] = None /\ status[j] = "available"}
     IN \E took \in SUBSET can :
          /\ Cardinality(took) = IF Cardinality(can) < free THEN Cardinality(can) ELSE free
          /\ pending' = [j \in Jobs |-> IF j \in took THEN c ELSE pending[j]]
  /\ phase' = [phase EXCEPT ![c] = "took"]
  /\ UNCHANGED <<status, holder, seenRun, seenAvail>>

\* The claim's transaction commits: its jobs run, and the lock is released.
Commit(c) ==
  /\ phase[c] = "took"
  /\ status' = [j \in Jobs |-> IF pending[j] = c THEN "running" ELSE status[j]]
  /\ pending' = [j \in Jobs |-> IF pending[j] = c THEN None ELSE pending[j]]
  /\ holder' = IF holder = c THEN None ELSE holder
  /\ phase' = [phase EXCEPT ![c] = "idle"]
  /\ UNCHANGED <<seenRun, seenAvail>>

\* A running job ends, which frees a place.
End(j) ==
  /\ status[j] = "running"
  /\ status' = [status EXCEPT ![j] = "done"]
  /\ UNCHANGED <<pending, holder, phase, seenRun, seenAvail>>

Next == (\E c \in Claimers : First(c) \/ Second(c) \/ Take(c) \/ Commit(c)) \/ (\E j \in Jobs : End(j))

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ status \in [Jobs -> {"available", "running", "done"}]
  /\ pending \in [Jobs -> Claimers \cup {None}]
  /\ holder \in Claimers \cup {None}
  /\ phase \in [Claimers -> {"idle", "locked", "snapped", "ready", "took"}]

AtMostLimitRunning == Cardinality(Running) <= Limit
====
