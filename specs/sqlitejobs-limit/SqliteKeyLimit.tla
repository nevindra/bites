---- MODULE SqliteKeyLimit ----
\* The jobs of one limit key of a sqlite/jobs kind, claimed by the Workers of the processes on the
\* SQLite file (ADR 0095, "Jobs of one key run at most so many at once", ADR 0122). A claim
\* (Queue.claim) is qDue, a read outside the write lock that says whether any job is due, then a
\* transaction begun IMMEDIATE whose one statement, qClaim, counts the key's running jobs, leaves the
\* key out when it is full, ranks its due jobs so a batch takes no more than the key's free places,
\* takes up to its batch, and commits. Nothing writes between that transaction's BEGIN and COMMIT,
\* so the count and the take are one step against every other claim.
\*
\* The promise:
\*   AtMostLimitRunning    no more of the key's jobs run at once than MaxRunningPerKey
\* and the race the documents accept (KindOptions.MaxRunningPerKey):
\*   AtMostLimitHandling   no more of the key's handlers run at once than MaxRunningPerKey,
\*                         which the limit does not promise: it counts rows, not handlers
EXTENDS Naturals, FiniteSets

CONSTANTS
  Jobs,       \* the key's jobs, model values
  Claims,     \* the claims, model values: each is one claim of a Worker, in any process on the file
  Batch,      \* how many jobs a claim asks for: the Worker's free workers of the queue
  Limit,      \* the kind's MaxRunningPerKey
  \* Plants: each is TRUE in the code; FALSE brings back the bug it guards.
  CountsRunning,  \* qClaim counts the key's running jobs (its CTE running)
  RanksBatch      \* qClaim takes no more of the key than its free places (n + place <= most)

VARIABLES
  status,    \* status[j]: "available", "running", "done", as committed
  handling,  \* the jobs whose handler is still at work
  phase      \* phase[k]: "waiting", "read" (qDue found a job due), "done"

vars == <<status, handling, phase>>

Running == {j \in Jobs : status[j] = "running"}
Min(a, b) == IF a < b THEN a ELSE b

Init ==
  /\ status = [j \in Jobs |-> "available"] /\ handling = {}
  /\ phase = [k \in Claims |-> "waiting"]

\* qDue: a read outside the lock. It does not count the key; when nothing is due, the claim ends.
Read(k) ==
  /\ phase[k] = "waiting"
  /\ phase' = [phase EXCEPT ![k] = IF \E j \in Jobs : status[j] = "available" THEN "read" ELSE "done"]
  /\ UNCHANGED <<status, handling>>

\* The claim's transaction: qClaim counts the running jobs of the key (none without CountsRunning),
\* takes nothing when the key is full, and up to the free places, or up to its batch without
\* RanksBatch, of the available jobs, and commits; their handlers start.
Claim(k) ==
  /\ phase[k] = "read"
  /\ LET count == IF CountsRunning THEN Cardinality(Running) ELSE 0
         avail == {j \in Jobs : status[j] = "available"}
         want  == IF count >= Limit THEN 0
                  ELSE IF RanksBatch THEN Min(Limit - count, Batch) ELSE Batch
     IN \E took \in SUBSET avail :
          /\ Cardinality(took) = Min(want, Cardinality(avail))
          /\ status' = [j \in Jobs |-> IF j \in took THEN "running" ELSE status[j]]
          /\ handling' = handling \cup took
  /\ phase' = [phase EXCEPT ![k] = "done"]

\* A running job's row ends, which frees a place: its handler returned and its attempt was
\* recorded, or the row ended while the handler still works (Cancel from another process, Job.Complete
\* committed, the lease taken back).
End(j) ==
  /\ status[j] = "running"
  /\ status' = [status EXCEPT ![j] = "done"]
  /\ \/ handling' = handling \ {j}
     \/ UNCHANGED handling
  /\ UNCHANGED phase

\* A handler whose row had already ended returns.
Return(j) ==
  /\ j \in handling /\ status[j] # "running"
  /\ handling' = handling \ {j}
  /\ UNCHANGED <<status, phase>>

Next == (\E k \in Claims : Read(k) \/ Claim(k)) \/ (\E j \in Jobs : End(j) \/ Return(j))

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ status \in [Jobs -> {"available", "running", "done"}]
  /\ handling \subseteq Jobs
  /\ Running \subseteq handling
  /\ phase \in [Claims -> {"waiting", "read", "done"}]

AtMostLimitRunning == Cardinality(Running) <= Limit
AtMostLimitHandling == Cardinality(handling) <= Limit
====
