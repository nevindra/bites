---- MODULE SqliteLease ----
\* One job of modules/sqlite/jobs, claimed by successive runs under a lease (ADR 0095, ADR 0122).
\* A run is one claim: the worker that took the job, ran its handler and recorded what came of it,
\* in this process or in another on the same file (the next release starting while the last stops).
\* The handler writes to the application's own tables in its own transaction, begun IMMEDIATE by the
\* pool, fenced by Job.Fence or completed with Job.Complete. Time is abstract: a lease is live or has
\* run out.
\*
\* What SQLite changes against JobLease.tla of pg/jobs: there is no row lock, only the database's one
\* write lock (writer). The handler's transaction takes it at BEGIN (sqlite.Pool.BeginTx begins
\* IMMEDIATE) and holds it until it commits, rolls back or its process dies; every other write (a
\* claim, the rescue, Cancel, the heartbeat, the record of an attempt, another run's transaction)
\* waits for it, and a statement that waited reads the newest committed row.
\*
\* The promises, in the words of ADR 0095:
\*   NoStaleWrite        a fenced write never lands from a run that no longer holds the job
\*   EndedOnlyByItsRun   only the run whose claim the row carries ends an attempt
\*   EffectOnce          with Job.Complete, the handler's write lands once (else at least once)
\*   AttemptsBounded     a job is never tried more than its MaxAttempts
\*   CompletedStaysCompleted   no later step moves a completed job
EXTENDS Naturals

CONSTANTS
  MaxRuns,       \* bound on the claims of the job
  MaxAttempts,   \* the job's MaxAttempts
  CompleteInTx,  \* the handler completes the job in its transaction (Job.Complete), not only fences it
  \* Plants: each is TRUE in the code; FALSE brings back the bug it guards.
  GuardClaim,            \* the writes that end an attempt carry claim = $2 (qComplete, qRetry, qFail, qRelease)
  FenceChecksClaim,      \* Job.Fence and Job.Complete check claim = $2 AND state = 'running' (qFence, qCompleteIn)
  CancelOnlyUnfinished   \* Queue.Cancel changes only an available or running job (qCancel)

None == 0
Runs == 1..MaxRuns

VARIABLES
  state,        \* the row's state: "available", "running", "completed", "failed", "cancelled"
  attempt,      \* the row's attempt
  claim,        \* the run whose claim token the row carries, or None
  expired,      \* the lease written by the last claim or heartbeat has run out
  writer,       \* the run whose open transaction holds the database's write lock, or None
  effects,      \* the handler's writes that have committed
  claimed,      \* how many runs have claimed the job
  run,          \* run[r]: "idle", "handling", "intx", "fenced", "completing", "committed", "lost", "ended"
  staleLanded,  \* a write committed by a run that no longer held the job (a history variable)
  foreignEnd    \* a run ended an attempt that was not its own (a history variable)

vars == <<state, attempt, claim, expired, writer, effects, claimed, run, staleLanded, foreignEnd>>

\* The write lock is free: a write of another connection runs now, and waits otherwise.
Free == writer = None

Init ==
  /\ state = "available" /\ attempt = 0 /\ claim = None /\ expired = FALSE /\ writer = None
  /\ effects = 0 /\ claimed = 0 /\ run = [r \in Runs |-> "idle"]
  /\ staleLanded = FALSE /\ foreignEnd = FALSE

\* Queue.claim: qDue reads, outside the lock, whether a job is due; sqlite.Tx then begins IMMEDIATE
\* and qClaim counts the attempt and writes a new token and a lease, and commits. Nothing else writes
\* between BEGIN and COMMIT, so the claim is one step. The rescue has already made a job whose
\* attempts are spent failed.
Claim ==
  /\ Free
  /\ state = "available" /\ claimed < MaxRuns /\ attempt < MaxAttempts
  /\ LET r == claimed + 1 IN
       /\ state' = "running" /\ attempt' = attempt + 1 /\ claim' = r /\ expired' = FALSE
       /\ claimed' = r /\ run' = [run EXCEPT ![r] = "handling"]
  /\ UNCHANGED <<writer, effects, staleLanded, foreignEnd>>

\* runner.beat: qHeartbeat extends the lease of a running row that still carries the run's claim. It
\* runs on the Worker's own connection, so it waits for a handler's transaction, its own run's too.
Heartbeat(r) ==
  /\ Free
  /\ run[r] \in {"handling", "committed"}
  /\ claim = r /\ state = "running" /\ expired
  /\ expired' = FALSE
  /\ UNCHANGED <<state, attempt, claim, writer, effects, claimed, run, staleLanded, foreignEnd>>

\* Time passes with no heartbeat reaching the row: a slow handler, a transaction that held the lock
\* past the heartbeat's wait, a dead process.
Expire ==
  /\ state = "running" /\ ~expired
  /\ expired' = TRUE
  /\ UNCHANGED <<state, attempt, claim, writer, effects, claimed, run, staleLanded, foreignEnd>>

\* Queue.rescue, from any process with a Worker or a Work on the file: qRescue makes a running job
\* whose lease ran out available again, or failed on its last attempt. It waits for the write lock.
Rescue ==
  /\ Free
  /\ state = "running" /\ expired
  /\ state' = IF attempt >= MaxAttempts THEN "failed" ELSE "available"
  /\ claim' = None
  /\ UNCHANGED <<attempt, expired, writer, effects, claimed, run, staleLanded, foreignEnd>>

\* Queue.Cancel: qCancel, a write, so it waits for a handler's transaction (a fence or a completion
\* not yet committed). The run is not stopped here: its next Fence or Complete finds the job gone.
\* Without its state check (CancelOnlyUnfinished FALSE) it cancels a finished job too.
Cancel ==
  /\ Free
  /\ CancelOnlyUnfinished => state \in {"available", "running"}
  /\ state' = "cancelled" /\ claim' = None
  /\ UNCHANGED <<attempt, expired, writer, effects, claimed, run, staleLanded, foreignEnd>>

\* The handler begins its transaction on the pool, IMMEDIATE, which takes the write lock, and writes
\* to the application's tables (not yet committed).
BeginTx(r) ==
  /\ run[r] = "handling" /\ Free
  /\ run' = [run EXCEPT ![r] = "intx"] /\ writer' = r
  /\ UNCHANGED <<state, attempt, claim, expired, effects, claimed, staleLanded, foreignEnd>>

\* What Job.Fence and Job.Complete check in the handler's transaction; without it (FenceChecksClaim
\* FALSE) they find the job's row whatever it carries.
Holds(r) == ~FenceChecksClaim \/ (claim = r /\ state = "running")

\* Job.Fence: qFence, a write that changes nothing, under the claim. The transaction already holds
\* the lock. A Fence that finds the job gone returns ErrLost and the transaction stays open, holding
\* the lock, until the handler rolls it back.
Fence(r) ==
  /\ run[r] = "intx" /\ ~CompleteInTx
  /\ run' = [run EXCEPT ![r] = IF Holds(r) THEN "fenced" ELSE "lost"]
  /\ UNCHANGED <<state, attempt, claim, expired, writer, effects, claimed, staleLanded, foreignEnd>>

\* Job.Complete: qCompleteIn, UPDATE ... SET state = 'completed' under the claim, keeping the claim,
\* in the handler's transaction: it lands when that transaction commits.
Complete(r) ==
  /\ run[r] = "intx" /\ CompleteInTx
  /\ run' = [run EXCEPT ![r] = IF Holds(r) THEN "completing" ELSE "lost"]
  /\ UNCHANGED <<state, attempt, claim, expired, writer, effects, claimed, staleLanded, foreignEnd>>

\* The handler commits: its write lands, with Complete the job is completed with it, and the write
\* lock is free again.
Commit(r) ==
  /\ run[r] \in {"fenced", "completing"}
  /\ effects' = effects + 1
  /\ staleLanded' = (staleLanded \/ claim # r \/ state # "running")
  /\ state' = IF run[r] = "completing" THEN "completed" ELSE state
  /\ writer' = None
  /\ run' = [run EXCEPT ![r] = "committed"]
  /\ UNCHANGED <<attempt, claim, expired, claimed, foreignEnd>>

\* An attempt ends: Queue.record writes what the handler returned, guarded by the claim (and, but
\* for the completion, by state = 'running'), once the write lock is free; a run whose Fence or
\* Complete was lost rolls its transaction back first. A write that matches no row changes nothing.
Owns(r) == ~GuardClaim \/ claim = r
MayWrite(r) == writer = None \/ writer = r
Ends(r) ==
  /\ run' = [run EXCEPT ![r] = "ended"]
  /\ writer' = None
  /\ UNCHANGED <<expired, effects, claimed, staleLanded>>

\* The handler returned nil after its transaction committed: qComplete.
RecordDone(r) ==
  /\ run[r] = "committed" /\ Free
  /\ IF Owns(r)
       THEN /\ state' = "completed" /\ claim' = None
            /\ foreignEnd' = (foreignEnd \/ claim # r)
       ELSE UNCHANGED <<state, claim, foreignEnd>>
  /\ UNCHANGED attempt
  /\ Ends(r)

\* The handler returned an error (a failure, or ErrLost from Fence or Complete), also after its
\* transaction committed: qRetry, or qFail on the last attempt.
RecordError(r) ==
  /\ run[r] \in {"handling", "lost", "committed"} /\ MayWrite(r)
  /\ IF Owns(r) /\ state = "running"
       THEN /\ state' = IF attempt >= MaxAttempts THEN "failed" ELSE "available"
            /\ claim' = None
            /\ foreignEnd' = (foreignEnd \/ claim # r)
       ELSE UNCHANGED <<state, claim, foreignEnd>>
  /\ UNCHANGED attempt
  /\ Ends(r)

\* The handler returned Snooze: qRelease gives the attempt back.
RecordSnooze(r) ==
  /\ run[r] \in {"handling", "committed"} /\ Free
  /\ IF Owns(r) /\ state = "running"
       THEN /\ state' = "available" /\ claim' = None /\ attempt' = attempt - 1
            /\ foreignEnd' = (foreignEnd \/ claim # r)
       ELSE UNCHANGED <<state, claim, attempt, foreignEnd>>
  /\ Ends(r)

\* The process dies: its open transaction is rolled back, freeing the lock, and nothing is recorded.
Crash(r) ==
  /\ run[r] \in {"handling", "intx", "fenced", "completing", "committed", "lost"}
  /\ writer' = IF writer = r THEN None ELSE writer
  /\ run' = [run EXCEPT ![r] = "ended"]
  /\ UNCHANGED <<state, attempt, claim, expired, effects, claimed, staleLanded, foreignEnd>>

Next ==
  \/ Claim \/ Expire \/ Rescue \/ Cancel
  \/ \E r \in Runs :
       \/ Heartbeat(r) \/ BeginTx(r) \/ Fence(r) \/ Complete(r) \/ Commit(r)
       \/ RecordDone(r) \/ RecordError(r) \/ RecordSnooze(r) \/ Crash(r)

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ state \in {"available", "running", "completed", "failed", "cancelled"}
  /\ attempt \in 0..MaxAttempts
  /\ claim \in {None} \cup Runs
  /\ expired \in BOOLEAN
  /\ writer \in {None} \cup Runs
  /\ effects \in 0..MaxRuns
  /\ claimed \in 0..MaxRuns
  /\ run \in [Runs -> {"idle", "handling", "intx", "fenced", "completing", "committed", "lost", "ended"}]
  \* The lock is held by exactly the run whose transaction is open.
  /\ \A r \in Runs : (writer = r) <=> (run[r] \in {"intx", "fenced", "completing", "lost"})

NoStaleWrite == ~staleLanded
EndedOnlyByItsRun == ~foreignEnd
EffectOnce == effects <= 1
AttemptsBounded == attempt <= MaxAttempts
\* A completed job stays completed: no later step of any run, nor Cancel, moves it.
CompletedStaysCompleted == [][state = "completed" => state' = "completed"]_vars
====
