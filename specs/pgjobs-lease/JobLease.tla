---- MODULE JobLease ----
\* One job of modules/pg/jobs, claimed by successive runs under a lease (ADR 0095).
\* A run is one claim: the worker that took the job, ran its handler and recorded what came of it.
\* The handler writes to the application's own tables in its own transaction, fenced by
\* Job.Fence or ended atomically with Job.Complete or Job.Fail. Time is abstract: a lease is live or has run out.
\*
\* The promises, in the words of ADR 0095:
\*   NoStaleWrite        a fenced write never lands from a run that no longer holds the job
\*   EndedOnlyByItsRun   only the run whose claim the row carries ends an attempt
\*   EffectOnce          with Job.Complete, the handler's write lands once (else at least once)
\*   AttemptsBounded     a job is never tried more than its MaxAttempts
\*   AWrittenLeaseHolds  a claim never commits a lease that has already run out, however long its
\*                       statement waited for the queue's row or the limit's lock
\*   AFailedBeatCancelsALapsedRun   a heartbeat that failed cancels every run whose lease ran out,
\*                       the time the statement waited included
EXTENDS Naturals

CONSTANTS
  MaxRuns,       \* bound on the claims of the job
  MaxAttempts,   \* the job's MaxAttempts
  CompleteInTx,  \* the handler completes the job in its transaction (Job.Complete), not only fences it
  \* Plants: each is TRUE in the code; FALSE brings back the bug it guards.
  GuardClaim,           \* the writes that end an attempt carry WHERE claim = $2 (queries.complete, retry, ...)
  CompleteGuardsState,  \* queries.complete carries AND state IN ('running', 'completed'), so it never overwrites Job.Fail
  FenceLocks,           \* Job.Fence takes FOR KEY SHARE, which the rescue's FOR UPDATE SKIP LOCKED passes over
  CancelWaits,          \* Queue.Cancel locks the row FOR UPDATE first, so it waits for a fence (queries.cancel)
  BeatReadsClockAfter,  \* runner.beat judges a lease after its failed statement, not as it was sent
  ClaimLeasesAfterWait  \* the claim counts the lease from when it writes the row (clock_timestamp()), not from its start

None == 0
Runs == 1..MaxRuns

VARIABLES
  state,        \* the row's state: "available", "running", "completed", "failed", "cancelled"
  attempt,      \* the row's attempt
  claim,        \* the run whose claim token the row carries, or None
  expired,      \* the lease written by the last claim or heartbeat has run out
  locked,       \* the run whose open transaction holds the job's row (Fence, Complete), or None
  effects,      \* the handler's writes that have committed
  claimed,      \* how many runs have claimed the job
  run,          \* run[r]: "idle", "handling", "intx", "fenced", "completing", "failing", "committed", "lost", "ended"
  staleLanded,  \* a write committed by a run that no longer held the job (a history variable)
  foreignEnd,   \* a run ended an attempt that was not its own (a history variable)
  shortLease,   \* a claim committed a lease already run out (a history variable)
  beater,       \* the run whose heartbeat statement is in flight and will fail, or None
  sentLapsed,   \* that run's lease had run out when the statement was sent
  unheard       \* a failed heartbeat left a run whose lease had run out uncancelled (a history variable)

vars == <<state, attempt, claim, expired, locked, effects, claimed, run, staleLanded, foreignEnd, shortLease, beater, sentLapsed, unheard>>
jobVars == <<state, attempt, claim, expired, locked, effects, claimed, run, staleLanded, foreignEnd, shortLease>>
beatVars == <<beater, sentLapsed, unheard>>
restVars == <<shortLease, beatVars>>  \* what only a claim or a failed heartbeat changes

Init ==
  /\ state = "available" /\ attempt = 0 /\ claim = None /\ expired = FALSE /\ locked = None
  /\ effects = 0 /\ claimed = 0 /\ run = [r \in Runs |-> "idle"]
  /\ staleLanded = FALSE /\ foreignEnd = FALSE /\ shortLease = FALSE
  /\ beater = None /\ sentLapsed = FALSE /\ unheard = FALSE

\* Client.claim: the claim statement takes an available job, counts the attempt and writes a new
\* token and a lease. The rescue has already made a job whose attempts are spent failed. The
\* statement may wait first, for a transaction that holds the queue's row (Pause, PauseOf, Resume) or
\* the limit's lock; a lease counted from before that wait (the plant) may have run out in it.
Claim ==
  /\ state = "available" /\ claimed < MaxRuns /\ attempt < MaxAttempts
  /\ LET r == claimed + 1 IN
       /\ state' = "running" /\ attempt' = attempt + 1 /\ claim' = r
       /\ \E over \in (IF ClaimLeasesAfterWait THEN {FALSE} ELSE BOOLEAN) :
            /\ expired' = over /\ shortLease' = (shortLease \/ over)
       /\ claimed' = r /\ run' = [run EXCEPT ![r] = "handling"]
  /\ UNCHANGED <<locked, effects, staleLanded, foreignEnd>>
  /\ UNCHANGED beatVars

\* runner.beat: the heartbeat extends the lease of a row that still carries the run's claim. It locks
\* the row FOR NO KEY UPDATE SKIP LOCKED: a fence's FOR KEY SHARE does not conflict with it, and a row
\* a completion or a failure not yet committed holds is passed over, its lease left as it was.
Heartbeat(r) ==
  /\ run[r] \in {"handling", "intx", "fenced", "completing", "failing", "committed"}
  /\ claim = r /\ state = "running" /\ expired
  /\ locked # None => run[locked] = "fenced"
  /\ expired' = FALSE
  /\ UNCHANGED <<state, attempt, claim, locked, effects, claimed, run, staleLanded, foreignEnd>>
  /\ UNCHANGED restVars

\* Time passes with no heartbeat reaching the row: a slow handler, a lost connection, a crash.
Expire ==
  /\ state = "running" /\ ~expired
  /\ expired' = TRUE
  /\ UNCHANGED <<state, attempt, claim, locked, effects, claimed, run, staleLanded, foreignEnd>>
  /\ UNCHANGED restVars

\* Client.rescue: a running job whose lease ran out is available again, or failed on its last
\* attempt. FOR UPDATE SKIP LOCKED passes over a row an open transaction holds.
Rescue ==
  /\ state = "running" /\ expired
  /\ locked = None
  /\ state' = IF attempt >= MaxAttempts THEN "failed" ELSE "available"
  /\ claim' = None
  /\ UNCHANGED <<attempt, expired, locked, effects, claimed, run, staleLanded, foreignEnd>>
  /\ UNCHANGED restVars

\* Client.Cancel: the operator cancels the job. Its sub-select takes FOR UPDATE, which waits for a
\* transaction that holds the row (a fence or a completion) and then re-reads it. Without that lock
\* (CancelWaits FALSE) the UPDATE alone takes FOR NO KEY UPDATE, which waits for a completion's
\* UPDATE but not for a fence's FOR KEY SHARE. The run is not stopped here: its next Fence or
\* Complete finds the job gone, and what it returns is not recorded.
Cancel ==
  /\ state \in {"available", "running"}
  /\ \/ locked = None
     \/ ~CancelWaits /\ locked # None /\ run[locked] = "fenced"
  /\ state' = "cancelled" /\ claim' = None
  /\ UNCHANGED <<attempt, expired, locked, effects, claimed, run, staleLanded, foreignEnd>>
  /\ UNCHANGED restVars

\* The handler begins its transaction and writes to the application's tables (not yet committed).
BeginTx(r) ==
  /\ run[r] = "handling"
  /\ run' = [run EXCEPT ![r] = "intx"]
  /\ UNCHANGED <<state, attempt, claim, expired, locked, effects, claimed, staleLanded, foreignEnd>>
  /\ UNCHANGED restVars

\* Job.Fence: SELECT ... WHERE id AND claim AND state = 'running' FOR KEY SHARE. Without the lock
\* (FenceLocks FALSE) it only checks.
Fence(r) ==
  /\ run[r] = "intx" /\ ~CompleteInTx
  /\ IF claim = r /\ state = "running"
       THEN /\ run' = [run EXCEPT ![r] = "fenced"]
            /\ locked' = IF FenceLocks THEN r ELSE locked
       ELSE /\ run' = [run EXCEPT ![r] = "lost"]
            /\ UNCHANGED locked
  /\ UNCHANGED <<state, attempt, claim, expired, effects, claimed, staleLanded, foreignEnd>>
  /\ UNCHANGED restVars

\* Job.Complete: UPDATE ... SET state = 'completed' WHERE id AND claim AND state = 'running', in the
\* handler's transaction: it holds the row until the transaction ends, as any UPDATE does.
Complete(r) ==
  /\ run[r] = "intx" /\ CompleteInTx
  /\ locked = None
  /\ IF claim = r /\ state = "running"
       THEN /\ run' = [run EXCEPT ![r] = "completing"] /\ locked' = r
       ELSE /\ run' = [run EXCEPT ![r] = "lost"] /\ UNCHANGED locked
  /\ UNCHANGED <<state, attempt, claim, expired, effects, claimed, staleLanded, foreignEnd>>
  /\ UNCHANGED restVars

\* Job.Fail: UPDATE ... SET state = 'failed' WHERE id AND claim AND state = 'running', in the
\* handler's transaction: it holds the row until the transaction ends and keeps the claim for record().
FailInTx(r) ==
  /\ run[r] = "intx" /\ CompleteInTx
  /\ locked = None
  /\ IF claim = r /\ state = "running"
       THEN /\ run' = [run EXCEPT ![r] = "failing"] /\ locked' = r
       ELSE /\ run' = [run EXCEPT ![r] = "lost"] /\ UNCHANGED locked
  /\ UNCHANGED <<state, attempt, claim, expired, effects, claimed, staleLanded, foreignEnd>>
  /\ UNCHANGED restVars

\* The handler commits: its write lands, and with Complete or Fail the job's terminal state lands with it.
Commit(r) ==
  /\ run[r] \in {"fenced", "completing", "failing"}
  /\ effects' = effects + 1
  /\ staleLanded' = (staleLanded \/ claim # r \/ state # "running")
  /\ state' = IF run[r] = "completing" THEN "completed"
              ELSE IF run[r] = "failing" THEN "failed"
              ELSE state
  /\ locked' = IF locked = r THEN None ELSE locked
  /\ run' = [run EXCEPT ![r] = "committed"]
  /\ UNCHANGED <<attempt, claim, expired, claimed, foreignEnd>>
  /\ UNCHANGED restVars

\* An attempt ends: Client.record writes what the handler returned, guarded by the claim (and, but
\* for the completion, by state = 'running'). A write that matches no row changes nothing.
Owns(r) == ~GuardClaim \/ claim = r
Ends(r) ==
  /\ run' = [run EXCEPT ![r] = "ended"]
  /\ UNCHANGED <<expired, locked, effects, claimed, staleLanded>>

\* The handler returned nil after its transaction committed: queries.complete.
RecordDone(r) ==
  /\ run[r] = "committed"
  /\ IF Owns(r) /\ (~CompleteGuardsState \/ state \in {"running", "completed"})
       THEN /\ state' = "completed" /\ claim' = None
            /\ foreignEnd' = (foreignEnd \/ claim # r)
       ELSE /\ IF Owns(r) /\ state = "failed" THEN claim' = None ELSE UNCHANGED claim
            /\ UNCHANGED <<state, foreignEnd>>
  /\ UNCHANGED attempt
  /\ Ends(r)
  /\ UNCHANGED restVars

\* The handler returned an error (a failure, or ErrLost from Fence, Complete or Fail), also after its
\* transaction committed: queries.retry, or queries.fail on the last attempt.
RecordError(r) ==
  /\ run[r] \in {"handling", "lost", "committed"}
  /\ IF Owns(r) /\ state = "running"
       THEN /\ state' = IF attempt >= MaxAttempts THEN "failed" ELSE "available"
            /\ claim' = None
            /\ foreignEnd' = (foreignEnd \/ claim # r)
       ELSE /\ IF Owns(r) /\ state = "failed" THEN claim' = None ELSE UNCHANGED claim
            /\ UNCHANGED <<state, foreignEnd>>
  /\ UNCHANGED attempt
  /\ Ends(r)
  /\ UNCHANGED restVars

\* The handler returned Snooze: queries.snooze gives the attempt back.
RecordSnooze(r) ==
  /\ run[r] \in {"handling", "committed"}
  /\ IF Owns(r) /\ state = "running"
       THEN /\ state' = "available" /\ claim' = None /\ attempt' = attempt - 1
            /\ foreignEnd' = (foreignEnd \/ claim # r)
       ELSE /\ IF Owns(r) /\ state = "failed" THEN claim' = None ELSE UNCHANGED claim
            /\ UNCHANGED <<state, attempt, foreignEnd>>
  /\ Ends(r)
  /\ UNCHANGED restVars

\* The instance dies: an open transaction is rolled back and nothing is recorded.
Crash(r) ==
  /\ run[r] \in {"handling", "intx", "fenced", "completing", "failing", "committed", "lost"}
  /\ locked' = IF locked = r THEN None ELSE locked
  /\ run' = [run EXCEPT ![r] = "ended"]
  /\ UNCHANGED <<state, attempt, claim, expired, effects, claimed, staleLanded, foreignEnd>>
  /\ UNCHANGED restVars

\* The lease run r counts on has run out: the row's, while it carries r's claim; a claim that is gone
\* was taken back after its lease ran out (or cancelled, which only a heartbeat that succeeds tells).
Lapsed(r) == claim # r \/ expired
Beats(r) == run[r] \in {"handling", "intx", "fenced", "completing", "failing", "committed", "lost"}

\* runner.beat sends a heartbeat that will fail: a lost connection, a statement past its timeout.
BeatSend(r) ==
  /\ beater = None /\ Beats(r)
  /\ beater' = r /\ sentLapsed' = Lapsed(r)
  /\ UNCHANGED <<jobVars, unheard>>

\* The statement has failed, after any of the other steps: runner.beat cancels, with ErrLost, the
\* runs whose lease it judges to have run out, on the clock read now (BeatReadsClockAfter) or on the
\* one read before the statement.
BeatFail ==
  /\ beater # None
  /\ LET judged == IF BeatReadsClockAfter THEN Lapsed(beater) ELSE sentLapsed
     IN unheard' = (unheard \/ (Beats(beater) /\ Lapsed(beater) /\ ~judged))
  /\ beater' = None /\ sentLapsed' = FALSE
  /\ UNCHANGED jobVars

Next ==
  \/ Claim \/ Expire \/ Rescue \/ Cancel \/ BeatFail
  \/ \E r \in Runs :
       \/ Heartbeat(r) \/ BeginTx(r) \/ Fence(r) \/ Complete(r) \/ FailInTx(r) \/ Commit(r)
       \/ RecordDone(r) \/ RecordError(r) \/ RecordSnooze(r) \/ Crash(r) \/ BeatSend(r)

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ state \in {"available", "running", "completed", "failed", "cancelled"}
  /\ attempt \in 0..MaxAttempts
  /\ claim \in {None} \cup Runs
  /\ expired \in BOOLEAN
  /\ locked \in {None} \cup Runs
  /\ effects \in 0..MaxRuns
  /\ claimed \in 0..MaxRuns
  /\ run \in [Runs -> {"idle", "handling", "intx", "fenced", "completing", "failing", "committed", "lost", "ended"}]

NoStaleWrite == ~staleLanded
EndedOnlyByItsRun == ~foreignEnd
EffectOnce == effects <= 1
AttemptsBounded == attempt <= MaxAttempts
AWrittenLeaseHolds == ~shortLease
AFailedBeatCancelsALapsedRun == ~unheard
\* A completed or failed job stays in its terminal state: no later step of any run moves it.
CompletedStaysCompleted == [][state = "completed" => state' = "completed"]_vars
FailedStaysFailed == [][state = "failed" => state' = "failed"]_vars
====
