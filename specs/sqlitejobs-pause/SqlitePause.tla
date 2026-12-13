---- MODULE SqlitePause ----
\* Pause and Resume of a sqlite/jobs queue against the claims of every process on the file (ADR 0095,
\* "A queue is paused and resumed", ADR 0122). A claim (Queue.claim) is two steps: qDue reads, outside
\* the write lock, whether a job of the queue is due and the queue is not paused; when one is, the
\* claim's transaction, begun IMMEDIATE, runs qClaim, which reads the pause again inside the lock and
\* takes a job, and commits. Pause and Resume are one write each, so each waits for a claim's
\* transaction and a claim's transaction waits for each: the three are serialized by the database's
\* one write lock, and a transaction is one step against the others.
\*
\* The promise:
\*   NoClaimWhilePaused   once Pause has returned, no claim of the queue commits a job until Resume
EXTENDS Naturals

CONSTANTS
  Claimers,          \* the claimers, a Worker or a Work in one of the processes on the file
  Jobs,              \* how many jobs of the queue are due at the start
  MaxReads,          \* bound on the claims a claimer begins
  MaxPauses,         \* bound on the Pauses
  \* Plant: TRUE in the code; FALSE brings back the bug it guards.
  ClaimChecksPause   \* qClaim reads paused_at inside the claim's transaction, not only qDue before it

VARIABLES
  available,  \* the queue's due jobs, committed
  running,    \* the queue's jobs a claim has taken, committed
  paused,     \* the queue's row has paused_at set, committed
  pauses,     \* how many Pauses have returned
  phase,      \* phase[c]: "idle", or "read" (qDue found a job due and the queue not paused)
  reads,      \* reads[c]: how many claims c began
  late        \* a claim committed a job while the queue was paused (a history variable)

vars == <<available, running, paused, pauses, phase, reads, late>>

Init ==
  /\ available = Jobs /\ running = 0 /\ paused = FALSE /\ pauses = 0
  /\ phase = [c \in Claimers |-> "idle"] /\ reads = [c \in Claimers |-> 0] /\ late = FALSE

\* Queue.claim, its first statement: qDue reads the committed rows, outside the lock. When nothing is
\* due, or the queue is paused, the claim ends here and takes no lock.
Read(c) ==
  /\ phase[c] = "idle" /\ reads[c] < MaxReads
  /\ reads' = [reads EXCEPT ![c] = reads[c] + 1]
  /\ phase' = [phase EXCEPT ![c] = IF available > 0 /\ ~paused THEN "read" ELSE "idle"]
  /\ UNCHANGED <<available, running, paused, pauses, late>>

\* Queue.claim, its transaction: BEGIN IMMEDIATE waits for the lock, qClaim takes a due job of a
\* queue whose row has no paused_at, read now, inside the lock, and the transaction commits. Without
\* that check (ClaimChecksPause FALSE) it takes the job qDue saw.
Claim(c) ==
  /\ phase[c] = "read"
  /\ LET takes == available > 0 /\ (ClaimChecksPause => ~paused) IN
       /\ available' = IF takes THEN available - 1 ELSE available
       /\ running' = IF takes THEN running + 1 ELSE running
       /\ late' = (late \/ (takes /\ paused))
  /\ phase' = [phase EXCEPT ![c] = "idle"]
  /\ UNCHANGED <<paused, pauses, reads>>

\* Queue.Pause: qPause, INSERT ... ON CONFLICT DO UPDATE, one write: it waits for a claim's
\* transaction, commits and returns.
Pause ==
  /\ pauses < MaxPauses
  /\ paused' = TRUE /\ pauses' = pauses + 1
  /\ UNCHANGED <<available, running, phase, reads, late>>

\* Queue.Resume: qResume, one write, clears paused_at.
Resume ==
  /\ paused
  /\ paused' = FALSE
  /\ UNCHANGED <<available, running, pauses, phase, reads, late>>

Next == Pause \/ Resume \/ \E c \in Claimers : Read(c) \/ Claim(c)

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ available \in 0..Jobs /\ running \in 0..Jobs /\ available + running = Jobs
  /\ paused \in BOOLEAN /\ pauses \in 0..MaxPauses
  /\ phase \in [Claimers -> {"idle", "read"}] /\ reads \in [Claimers -> 0..MaxReads]
  /\ late \in BOOLEAN

NoClaimWhilePaused == ~late
====
