---- MODULE QueuePause ----
\* A Pause of a pgjobs queue against the claims of every instance (ADR 0095, "A queue is paused and
\* resumed"). A claim is one statement under READ COMMITTED: it reads the queue's row in the snapshot
\* taken when it starts, and its FOR SHARE then waits for a Pause that holds the row and reads the
\* row's newest version. Each claimer makes the queue's row before its first claim.
\*
\* The promise:
\*   NoClaimAfterPause   once Pause has returned, no claim of the queue commits a job
EXTENDS Naturals

CONSTANTS
  Claimers,          \* the claim statements of the instances, model values
  \* Plants: each is TRUE in the code; FALSE brings back the bug it guards.
  ClaimLocksQueue,   \* the claim reads the queue's row FOR SHARE (queries.claim)
  EnsureRows         \* a claimer makes the queue's row before it claims (queries.ensureQueues)

VARIABLES
  rowExists,   \* the queue's row is committed in the table of queues
  paused,      \* the row's paused_at is set, committed
  pause,       \* the Pause: "idle", "holding" (its statement holds the row, uncommitted), "returned"
  inserting,   \* the holding Pause is inserting the row, which did not exist
  phase,       \* phase[c]: "idle", "ready" (rows made), "started" (snapshot taken), "decided", "done"
  seenRow,     \* seenRow[c]: the row was in c's snapshot
  seenPaused,  \* seenPaused[c]: paused, in c's snapshot
  share,       \* share[c]: c holds the row FOR SHARE
  takes,       \* takes[c]: c's statement will commit a claimed job
  late         \* a claim committed a job after Pause returned (a history variable)

vars == <<rowExists, paused, pause, inserting, phase, seenRow, seenPaused, share, takes, late>>

Init ==
  /\ rowExists = FALSE /\ paused = FALSE /\ pause = "idle" /\ inserting = FALSE
  /\ phase = [c \in Claimers |-> "idle"] /\ seenRow = [c \in Claimers |-> FALSE]
  /\ seenPaused = [c \in Claimers |-> FALSE] /\ share = [c \in Claimers |-> FALSE]
  /\ takes = [c \in Claimers |-> FALSE] /\ late = FALSE

\* Client.claim, before the first claim: INSERT ... ON CONFLICT (queue) DO NOTHING, which waits for a
\* Pause inserting the same row.
Ensure(c) ==
  /\ phase[c] = "idle" /\ ~(pause = "holding" /\ inserting)
  /\ phase' = [phase EXCEPT ![c] = "ready"]
  /\ rowExists' = (rowExists \/ EnsureRows)
  /\ UNCHANGED <<paused, pause, inserting, seenRow, seenPaused, share, takes, late>>

\* The claim statement starts: its snapshot holds the committed row, if any.
Start(c) ==
  /\ phase[c] = "ready"
  /\ phase' = [phase EXCEPT ![c] = "started"]
  /\ seenRow' = [seenRow EXCEPT ![c] = rowExists]
  /\ seenPaused' = [seenPaused EXCEPT ![c] = paused]
  /\ UNCHANGED <<rowExists, paused, pause, inserting, share, takes, late>>

\* The sub-select on the row: FOR SHARE waits for a Pause holding a row of the snapshot, then reads
\* its newest committed version; without the lock it reads the snapshot. No row reads as NULL.
Decide(c) ==
  /\ phase[c] = "started"
  /\ IF ClaimLocksQueue /\ seenRow[c]
       THEN /\ ~(pause = "holding" /\ ~inserting)
            /\ share' = [share EXCEPT ![c] = TRUE]
            /\ takes' = [takes EXCEPT ![c] = ~paused]
       ELSE /\ takes' = [takes EXCEPT ![c] = ~(seenRow[c] /\ seenPaused[c])]
            /\ UNCHANGED share
  /\ phase' = [phase EXCEPT ![c] = "decided"]
  /\ UNCHANGED <<rowExists, paused, pause, inserting, seenRow, seenPaused, late>>

\* The claim statement commits, and releases the row.
Finish(c) ==
  /\ phase[c] = "decided"
  /\ late' = (late \/ (takes[c] /\ pause = "returned"))
  /\ share' = [share EXCEPT ![c] = FALSE]
  /\ phase' = [phase EXCEPT ![c] = "done"]
  /\ UNCHANGED <<rowExists, paused, pause, inserting, seenRow, seenPaused, takes>>

\* Client.Pause: INSERT ... ON CONFLICT DO UPDATE takes the row's lock, waiting for every FOR SHARE,
\* or inserts the row when there is none.
PauseBegin ==
  /\ pause = "idle"
  /\ \A c \in Claimers : ~share[c]
  /\ pause' = "holding" /\ inserting' = ~rowExists
  /\ UNCHANGED <<rowExists, paused, phase, seenRow, seenPaused, share, takes, late>>

\* Pause commits and returns.
PauseCommit ==
  /\ pause = "holding"
  /\ pause' = "returned" /\ paused' = TRUE /\ rowExists' = TRUE /\ inserting' = FALSE
  /\ UNCHANGED <<phase, seenRow, seenPaused, share, takes, late>>

Next ==
  \/ PauseBegin \/ PauseCommit
  \/ \E c \in Claimers : Ensure(c) \/ Start(c) \/ Decide(c) \/ Finish(c)

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ rowExists \in BOOLEAN /\ paused \in BOOLEAN /\ inserting \in BOOLEAN
  /\ pause \in {"idle", "holding", "returned"}
  /\ phase \in [Claimers -> {"idle", "ready", "started", "decided", "done"}]
  /\ seenRow \in [Claimers -> BOOLEAN] /\ seenPaused \in [Claimers -> BOOLEAN]
  /\ share \in [Claimers -> BOOLEAN] /\ takes \in [Claimers -> BOOLEAN] /\ late \in BOOLEAN

NoClaimAfterPause == ~late
====
