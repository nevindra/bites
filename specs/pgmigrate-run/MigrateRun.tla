---- MODULE MigrateRun ----
\* Instances of an application that start together and each call pg/migrate.Run on one database
\* (ADR 0098). Run applies a set's versions one transaction at a time: it takes the advisory lock,
\* reads the versions recorded in bites_migrations, applies the next one and records it, and
\* commits. Under READ COMMITTED each statement reads what is committed when it starts. The record
\* is a row under a primary key (set, version): an insert of a version another transaction has
\* recorded and not yet committed waits for it, and fails once that one commits.
\*
\* The promise:
\*   NoRunFails   instances that start together all succeed: none fails on another's work
EXTENDS Naturals

CONSTANTS
  Instances,   \* the instances calling Run, model values
  Versions,    \* the set's versions
  \* Plant: TRUE in the code; FALSE brings back the bug it guards.
  LockFirst    \* each transaction takes the advisory lock before it reads the recorded versions

None == 0

VARIABLES
  holder,     \* the instance whose transaction holds the lock, or None
  recorded,   \* the highest version committed in bites_migrations
  pending,    \* pending[i]: the version i's transaction has recorded, uncommitted, or None
  seen,       \* seen[i]: the version i's transaction read as recorded
  pc          \* pc[i]: "begin", "read", "apply", "commit", "done", "failed"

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

\* qApplied: read the versions recorded, committed. All applied: commit and stop.
Read(i) ==
  /\ pc[i] = "read"
  /\ seen' = [seen EXCEPT ![i] = recorded]
  /\ IF recorded >= Versions
       THEN /\ pc' = [pc EXCEPT ![i] = "done"] /\ Release(i)
       ELSE /\ pc' = [pc EXCEPT ![i] = "apply"] /\ UNCHANGED holder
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

Next == \E i \in Instances : Begin(i) \/ Read(i) \/ Apply(i) \/ Commit(i)

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ holder \in {None} \cup Instances
  /\ recorded \in 0..Versions
  /\ pending \in [Instances -> 0..Versions]
  /\ pc \in [Instances -> {"begin", "read", "apply", "commit", "done", "failed"}]

NoRunFails == \A i \in Instances : pc[i] # "failed"
====
