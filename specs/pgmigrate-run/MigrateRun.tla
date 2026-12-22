---- MODULE MigrateRun ----
\* Instances of an application that start together and each call pg/migrate.Run on one database
\* (ADR 0098). Run applies a set's versions one transaction at a time: it takes the advisory lock,
\* reads the versions recorded in bites_migrations, applies the next one and records it, and
\* commits. Under READ COMMITTED each statement reads what is committed when it starts. The record
\* is a row under a primary key (set, version): an insert of a version another transaction has
\* recorded and not yet committed waits for it, and fails once that one commits.
\*
\* A version marked -- bites:no-transaction holds one statement, CREATE INDEX CONCURRENTLY, that
\* runs outside a transaction. The step that finds it next commits, which releases the lock, takes
\* the same advisory lock for its session, reads the versions again, runs the statement, records it
\* in a statement of its own and unlocks. CREATE INDEX CONCURRENTLY waits for every older
\* snapshot to end, and a statement that waits for a lock holds one, so Postgres's deadlock
\* detector fails one of the two.
\*
\* The promise:
\*   NoRunFails   instances that start together all succeed: none fails on another's work
EXTENDS Naturals

CONSTANTS
  Instances,   \* the instances calling Run, model values
  Versions,    \* the set's versions
  NoTx,        \* the versions marked -- bites:no-transaction
  \* Plants: TRUE in the code; FALSE brings back the bug each guards.
  LockFirst,   \* each transaction takes the advisory lock before it reads the recorded versions
  PollSession  \* the session lock is tried and tried again, never waited for in an open statement

None == 0

VARIABLES
  holder,     \* the instance whose transaction holds the lock, or None
  recorded,   \* the highest version committed in bites_migrations
  pending,    \* pending[i]: the version i's transaction has recorded, uncommitted, or None
  seen,       \* seen[i]: the version i's transaction read as recorded
  pc          \* pc[i]: "begin", "read", "apply", "commit", "session" (between the commit and the
              \* session lock), "waiting" (in a statement that waits for it), "check", "build",
              \* "record", "done", "failed"

vars == <<holder, recorded, pending, seen, pc>>

Init ==
  /\ holder = None /\ recorded = 0
  /\ pending = [i \in Instances |-> None] /\ seen = [i \in Instances |-> 0]
  /\ pc = [i \in Instances |-> "begin"]

\* Begin a transaction of step: qLock, which waits for the transaction that holds the lock.
Begin(i) ==
  /\ pc[i] = "begin"
  /\ IF LockFirst THEN holder = None /\ holder' = i ELSE UNCHANGED holder
  /\ pc' = [pc EXCEPT ![i] = "read"]
  /\ UNCHANGED <<recorded, pending, seen>>

Release(i) == holder' = IF holder = i THEN None ELSE holder

\* qApplied: read the versions recorded, committed. All applied: commit and stop. The next one
\* runs outside a transaction: commit, which releases the lock.
Read(i) ==
  /\ pc[i] = "read"
  /\ seen' = [seen EXCEPT ![i] = recorded]
  /\ CASE recorded >= Versions -> /\ pc' = [pc EXCEPT ![i] = "done"] /\ Release(i)
       [] recorded < Versions /\ (recorded + 1) \in NoTx ->
            /\ pc' = [pc EXCEPT ![i] = "session"] /\ Release(i)
       [] OTHER -> /\ pc' = [pc EXCEPT ![i] = "apply"] /\ UNCHANGED holder
  /\ UNCHANGED <<recorded, pending>>

\* The next version's SQL and qRecord. The insert waits while another transaction has recorded
\* the same version uncommitted, and fails once it is committed.
Apply(i) ==
  /\ pc[i] = "apply"
  /\ LET v == seen[i] + 1 IN
       /\ \A j \in Instances \ {i} : pending[j] # v
       /\ IF recorded >= v
            THEN /\ pc' = [pc EXCEPT ![i] = "failed"] /\ Release(i)
                 /\ UNCHANGED pending
            ELSE /\ pending' = [pending EXCEPT ![i] = v] /\ pc' = [pc EXCEPT ![i] = "commit"]
                 /\ UNCHANGED holder
  /\ UNCHANGED <<recorded, seen>>

Commit(i) ==
  /\ pc[i] = "commit"
  /\ recorded' = pending[i]
  /\ pending' = [pending EXCEPT ![i] = None]
  /\ pc' = [pc EXCEPT ![i] = IF pending[i] = Versions THEN "done" ELSE "begin"]
  /\ Release(i)
  /\ UNCHANGED seen

\* qSessionLock. Polled, it is one short statement after another; waited for, it is one statement
\* that stays open until the lock is free.
SessionLock(i) ==
  /\ pc[i] = "session"
  /\ IF holder = None
       THEN /\ holder' = i /\ pc' = [pc EXCEPT ![i] = "check"]
       ELSE /\ ~PollSession /\ pc' = [pc EXCEPT ![i] = "waiting"] /\ UNCHANGED holder
  /\ UNCHANGED <<recorded, pending, seen>>

Granted(i) ==
  /\ pc[i] = "waiting" /\ holder = None
  /\ holder' = i
  /\ pc' = [pc EXCEPT ![i] = "check"]
  /\ UNCHANGED <<recorded, pending, seen>>

\* qApplied again, under the session lock: applied by another meanwhile, unlock and go on.
Check(i) ==
  /\ pc[i] = "check"
  /\ IF recorded >= seen[i] + 1
       THEN /\ pc' = [pc EXCEPT ![i] = "begin"] /\ Release(i)
       ELSE /\ pc' = [pc EXCEPT ![i] = "build"] /\ UNCHANGED holder
  /\ UNCHANGED <<recorded, pending, seen>>

\* CREATE INDEX CONCURRENTLY ends once no other instance has a statement open that began before.
Build(i) ==
  /\ pc[i] = "build"
  /\ \A j \in Instances \ {i} : pc[j] # "waiting"
  /\ pc' = [pc EXCEPT ![i] = "record"]
  /\ UNCHANGED <<holder, recorded, pending, seen>>

\* The build waits for a statement that waits for the builder's lock: Postgres fails one of them.
Deadlock(i) ==
  /\ pc[i] = "build"
  /\ \E j \in Instances \ {i} :
       /\ pc[j] = "waiting"
       /\ \/ pc' = [pc EXCEPT ![i] = "failed"] /\ Release(i)
          \/ pc' = [pc EXCEPT ![j] = "failed"] /\ UNCHANGED holder
  /\ UNCHANGED <<recorded, pending, seen>>

\* qRecord in a statement of its own, then qSessionUnlock; the run goes on to the next step.
Record(i) ==
  /\ pc[i] = "record"
  /\ recorded' = seen[i] + 1
  /\ pc' = [pc EXCEPT ![i] = "begin"]
  /\ Release(i)
  /\ UNCHANGED <<pending, seen>>

Next == \E i \in Instances :
  \/ Begin(i) \/ Read(i) \/ Apply(i) \/ Commit(i)
  \/ SessionLock(i) \/ Granted(i) \/ Check(i) \/ Build(i) \/ Deadlock(i) \/ Record(i)

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ holder \in {None} \cup Instances
  /\ recorded \in 0..Versions
  /\ pending \in [Instances -> 0..Versions]
  /\ pc \in [Instances -> {"begin", "read", "apply", "commit", "session", "waiting", "check",
                           "build", "record", "done", "failed"}]

NoRunFails == \A i \in Instances : pc[i] # "failed"
====
