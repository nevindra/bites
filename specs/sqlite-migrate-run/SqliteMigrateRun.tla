---- MODULE SqliteMigrateRun ----
\* Processes of an application that start together on one SQLite file and each call Migrate on a
\* sqlite.Pool of their own (ADR 0122, modules/sqlite). The README gives each step with the
\* function it was read at.
\*
\* Opening: the pool's first connection sets journal_mode WAL (dsn). On a new file the change takes
\* the file's exclusive lock; a process that opens meanwhile waits for it up to the busy timeout and
\* then gets SQLITE_BUSY, which Pool.Migrate tries again every 50 ms until its context ends.
\*
\* The check: before it takes any lock, Migrate reads whether bites_migrations exists and which
\* versions it records (upToDate); with every version of its code recorded it returns, having
\* written nothing. A WAL reader waits for no writer and sees what is committed.
\*
\* A version is one sqlite.Tx: BEGIN, which with _txlock=immediate takes the database's one write
\* lock (waiting up to the busy timeout, then SQLITE_BUSY, which runMigrations tries again every
\* 50 ms until its context ends); CREATE TABLE IF NOT EXISTS bites_migrations; the read of the
\* versions recorded (appliedVersion); the version's SQL; the record (qRecord, primary key (set,
\* version)); COMMIT. SQLite has one writer, so there is no row lock and no wait on another's
\* uncommitted row as in Postgres: a write needs the write lock, and a transaction that began
\* deferred, has read, and then writes after another committed gets SQLITE_BUSY_SNAPSHOT (WAL).
\*
\* The promises:
\*   NoRunFails           processes that start together all succeed: none fails on another's work
\*   EachVersionOnce      no version's SQL is committed twice
\*   DoneMeansApplied     a process whose Migrate returned finds every version of its code applied
EXTENDS Naturals

CONSTANTS
  Processes,   \* the processes calling Pool.Migrate on one file, model values
  Versions,    \* the set's versions in the newest code
  Older,       \* processes running the code before the last version (a release that still stops)
  Deadline,    \* the caller's context may end while a process waits for another's lock
  \* Plants: TRUE in the code; FALSE brings back the bug each guards.
  RetryOpen,   \* Pool.Migrate tries an open that got SQLITE_BUSY again every 50 ms
  RetryBusy,   \* runMigrations tries a step that got ErrContention again every 50 ms
  Immediate,   \* a read-write sqlite.Tx begins IMMEDIATE (dsn's _txlock), taking the write lock at BEGIN
  ChecksVersions \* upToDate ends Migrate only when every version of this code is recorded

None == 0

\* The versions process p's code holds.
Target(p) == IF p \in Older THEN Versions - 1 ELSE Versions

VARIABLES
  wal,        \* the file is a WAL database
  converter,  \* the process turning the new file to WAL, holding its exclusive lock, or None
  writer,     \* the process whose transaction holds the write lock, or None
  table,      \* bites_migrations exists, committed
  recorded,   \* the highest version committed in bites_migrations
  applied,    \* applied[v]: how many times version v's SQL was committed
  seen,       \* seen[p]: the version p's transaction read as recorded
  pc          \* pc[p]: "open", "converting", "check", "begin", "read", "apply", "commit", "done", "failed"

vars == <<wal, converter, writer, table, recorded, applied, seen, pc>>

Init ==
  /\ wal = FALSE /\ converter = None /\ writer = None /\ table = FALSE
  /\ recorded = 0 /\ applied = [v \in 1..Versions |-> 0]
  /\ seen = [p \in Processes |-> 0]
  /\ pc = [p \in Processes |-> "open"]

Go(p, to) == pc' = [pc EXCEPT ![p] = to]

\* The first connection of the first process on a new file turns it to WAL, under its exclusive lock.
OpenConvert(p) ==
  /\ pc[p] = "open" /\ ~wal /\ converter = None
  /\ converter' = p /\ Go(p, "converting")
  /\ UNCHANGED <<wal, writer, table, recorded, applied, seen>>

ConvertDone(p) ==
  /\ pc[p] = "converting"
  /\ wal' = TRUE /\ converter' = None /\ Go(p, "check")
  /\ UNCHANGED <<writer, table, recorded, applied, seen>>

\* A file that is already WAL opens with no lock: setting WAL again changes nothing.
OpenWal(p) ==
  /\ pc[p] = "open" /\ wal
  /\ Go(p, "check")
  /\ UNCHANGED <<wal, converter, writer, table, recorded, applied, seen>>

\* An open that waited past the busy timeout for another's conversion: SQLITE_BUSY. Tried again
\* (RetryOpen), it is no step: the process stays at "open" until the conversion is done.
OpenBusy(p) ==
  /\ pc[p] = "open" /\ converter # None /\ converter # p
  /\ ~RetryOpen
  /\ Go(p, "failed")
  /\ UNCHANGED <<wal, converter, writer, table, recorded, applied, seen>>

\* upToDate: the read of sqlite_schema and, with the table there, of the versions recorded. Both
\* only see what is committed, and recorded only grows, so the two reads are one step. With nothing
\* to apply Migrate returns here; else it goes on to BEGIN.
Check(p) ==
  /\ pc[p] = "check"
  /\ IF table /\ (recorded >= Target(p) \/ ~ChecksVersions)
       THEN Go(p, "done")
       ELSE Go(p, "begin")
  /\ UNCHANGED <<wal, converter, writer, table, recorded, applied, seen>>

\* BEGIN and CREATE TABLE IF NOT EXISTS bites_migrations. IMMEDIATE takes the write lock at BEGIN.
\* Deferred, BEGIN takes nothing, and the CREATE is a write (it takes the lock) only while the table
\* does not exist yet; once it exists the CREATE only reads the schema.
Begin(p) ==
  /\ pc[p] = "begin"
  /\ IF Immediate \/ ~table
       THEN writer = None /\ writer' = p
       ELSE UNCHANGED writer
  /\ Go(p, "read")
  /\ UNCHANGED <<wal, converter, table, recorded, applied, seen>>

\* A BEGIN IMMEDIATE that waited past the busy timeout is ErrContention, which RetryBusy tries again
\* (no step). Deferred, it is the CREATE that waited, and its SQLITE_BUSY is returned as it is
\* ("creating bites_migrations"), never ErrContention, so no retry catches it.
BeginBusy(p) ==
  /\ pc[p] = "begin" /\ writer # None
  /\ IF Immediate THEN ~RetryBusy ELSE ~table
  /\ Go(p, "failed")
  /\ UNCHANGED <<wal, converter, writer, table, recorded, applied, seen>>

\* The caller's context ends while the process waits for another's lock (Deadline): Migrate
\* returns the context's error.
GiveUp(p) ==
  /\ Deadline
  /\ \/ pc[p] = "open" /\ converter # None /\ converter # p
     \/ pc[p] = "begin" /\ writer # None /\ writer # p
  /\ Go(p, "failed")
  /\ UNCHANGED <<wal, converter, writer, table, recorded, applied, seen>>

Release(p) == writer' = IF writer = p THEN None ELSE writer

\* appliedVersion: the versions recorded, committed (under the lock, or a deferred snapshot). All of
\* this code's versions applied: the transaction commits and Migrate returns.
Read(p) ==
  /\ pc[p] = "read"
  /\ seen' = [seen EXCEPT ![p] = recorded]
  /\ IF recorded >= Target(p)
       THEN /\ Go(p, "done") /\ Release(p)
            /\ table' = (table \/ writer = p)
       ELSE /\ Go(p, "apply") /\ UNCHANGED <<writer, table>>
  /\ UNCHANGED <<wal, converter, recorded, applied>>

\* The version's SQL and qRecord. Holding the write lock, a version already recorded fails (its
\* CREATE TABLE, or the record's primary key). Deferred without the lock, the first write needs it:
\* SQLITE_BUSY while another holds it, SQLITE_BUSY_SNAPSHOT when another committed since the read;
\* the version's SQL is translated, so either is ErrContention, rolled back and tried again
\* (RetryBusy).
Apply(p) ==
  /\ pc[p] = "apply"
  /\ LET v == seen[p] + 1 IN
       IF writer = p
         THEN IF recorded >= v
                THEN Go(p, "failed") /\ Release(p) /\ UNCHANGED table
                ELSE Go(p, "commit") /\ UNCHANGED <<writer, table>>
         ELSE IF writer = None /\ recorded = seen[p]
                THEN writer' = p /\ Go(p, "commit") /\ UNCHANGED table
                ELSE Go(p, IF RetryBusy THEN "begin" ELSE "failed") /\ UNCHANGED <<writer, table>>
  /\ UNCHANGED <<wal, converter, recorded, applied, seen>>

Commit(p) ==
  /\ pc[p] = "commit"
  /\ LET v == seen[p] + 1 IN
       /\ recorded' = v
       /\ applied' = [applied EXCEPT ![v] = @ + 1]
       /\ Go(p, IF v = Target(p) THEN "done" ELSE "begin")
  /\ table' = TRUE
  /\ Release(p)
  /\ UNCHANGED <<wal, converter, seen>>

Next == \E p \in Processes :
  \/ OpenConvert(p) \/ ConvertDone(p) \/ OpenWal(p) \/ OpenBusy(p)
  \/ Check(p) \/ Begin(p) \/ BeginBusy(p) \/ GiveUp(p) \/ Read(p) \/ Apply(p) \/ Commit(p)

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ wal \in BOOLEAN /\ table \in BOOLEAN
  /\ converter \in {None} \cup Processes
  /\ writer \in {None} \cup Processes
  /\ recorded \in 0..Versions
  /\ applied \in [1..Versions -> Nat]
  /\ seen \in [Processes -> 0..Versions]
  /\ pc \in [Processes -> {"open", "converting", "check", "begin", "read", "apply", "commit", "done", "failed"}]

NoRunFails == \A p \in Processes : pc[p] # "failed"

EachVersionOnce == \A v \in 1..Versions : applied[v] <= 1

DoneMeansApplied == \A p \in Processes : pc[p] = "done" => recorded >= Target(p)
====
