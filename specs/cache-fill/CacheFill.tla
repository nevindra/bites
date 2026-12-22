---- MODULE CacheFill ----
\* A Set or a Forget of bites/cache against a Remember that is computing the same key on another
\* instance (ADR 0105), through a Store both share. A writer commits to the source of truth, leaves
\* a note under the key (a token no earlier write left) and then changes the value: Set stores the
\* new one, Forget removes it. A run reads the note, computes from the source, stores what it got,
\* reads the note again and, when a note is there that was not there before, removes the value it
\* stored with DeleteIf. Every step is one operation of the Store, atomic for its key. Nothing
\* compares a clock. The Memory store does not take this path: it counts the writes of a key under
\* its mutex and stores in one step.
\*
\* The promise:
\*   NoStaleFill   once every writer and every run has finished, a value that a run put in the cache
\*                 and that is still there is the current one of the source
EXTENDS Naturals

CONSTANTS
  Writers,         \* the instances that commit and then Set or Forget, a set of numbers
  Fills,           \* the instances whose Remember computes the key, a set of numbers
  \* Plants: each is TRUE in the code; FALSE brings back the bug it guards.
  NoteBeforeValue, \* a writer leaves its note before it changes the value
  SetLeavesNote,   \* Set leaves a note, as Forget does
  NoteReadFirst,   \* a run reads the note before it reads the source
  CheckAfterStore, \* a run reads the note again after it stores, not before
  TokenIsNew       \* each note is one no earlier write left, not an instant that can repeat

None == 0

VARIABLES
  db,     \* the version the source of truth holds
  val,    \* the version the cache holds, or None
  filled, \* the value in the cache was put there by a run (history)
  note,   \* the note under the key, or None
  wpc,    \* wpc[w]: "idle", "committed", "noted", "changed", "done"
  kind,   \* kind[w]: "none" before the commit, then "set" or "forget"
  cmt,    \* cmt[w]: the version w committed
  fpc,    \* fpc[f]: "idle", "noted", "computed", "both", "checked", "stored", "done"
  seen,   \* seen[f]: the note f read before it computed
  got     \* got[f]: the version f computed

vars == <<db, val, filled, note, wpc, kind, cmt, fpc, seen, got>>

Init ==
  /\ db = 1 /\ val = None /\ filled = FALSE /\ note = None
  /\ wpc = [w \in Writers |-> "idle"] /\ kind = [w \in Writers |-> "none"]
  /\ cmt = [w \in Writers |-> 0]
  /\ fpc = [f \in Fills |-> "idle"] /\ seen = [f \in Fills |-> None]
  /\ got = [f \in Fills |-> 0]

Token(w) == IF TokenIsNew THEN w ELSE 1
Noting(w) == kind[w] = "forget" \/ SetLeavesNote

Commit(w) ==
  /\ wpc[w] = "idle"
  /\ db' = db + 1 /\ cmt' = [cmt EXCEPT ![w] = db + 1]
  /\ wpc' = [wpc EXCEPT ![w] = "committed"]
  /\ \E k \in {"set", "forget"} : kind' = [kind EXCEPT ![w] = k]
  /\ UNCHANGED <<val, filled, note, fpc, seen, got>>

Note(w) ==
  /\ Noting(w)
  /\ wpc[w] = IF NoteBeforeValue THEN "committed" ELSE "changed"
  /\ note' = Token(w)
  /\ wpc' = [wpc EXCEPT ![w] = IF NoteBeforeValue THEN "noted" ELSE "done"]
  /\ UNCHANGED <<db, val, filled, kind, cmt, fpc, seen, got>>

\* Store.Set of the new value, or Store.Delete.
Change(w) ==
  /\ wpc[w] = IF Noting(w) /\ NoteBeforeValue THEN "noted" ELSE "committed"
  /\ val' = IF kind[w] = "set" THEN cmt[w] ELSE None
  /\ filled' = FALSE
  /\ wpc' = [wpc EXCEPT ![w] = IF Noting(w) /\ ~NoteBeforeValue THEN "changed" ELSE "done"]
  /\ UNCHANGED <<db, note, kind, cmt, fpc, seen, got>>

ReadNote(f) ==
  /\ fpc[f] = IF NoteReadFirst THEN "idle" ELSE "computed"
  /\ seen' = [seen EXCEPT ![f] = note]
  /\ fpc' = [fpc EXCEPT ![f] = IF NoteReadFirst THEN "noted" ELSE "both"]
  /\ UNCHANGED <<db, val, filled, note, wpc, kind, cmt, got>>

\* The function of the Remember reads the source.
Source(f) ==
  /\ fpc[f] = IF NoteReadFirst THEN "noted" ELSE "idle"
  /\ got' = [got EXCEPT ![f] = db]
  /\ fpc' = [fpc EXCEPT ![f] = IF NoteReadFirst THEN "both" ELSE "computed"]
  /\ UNCHANGED <<db, val, filled, note, wpc, kind, cmt, seen>>

Changed(f) == note # None /\ note # seen[f]

StoreValue(f) ==
  /\ fpc[f] = IF CheckAfterStore THEN "both" ELSE "checked"
  /\ val' = got[f] /\ filled' = TRUE
  /\ fpc' = [fpc EXCEPT ![f] = IF CheckAfterStore THEN "stored" ELSE "done"]
  /\ UNCHANGED <<db, note, wpc, kind, cmt, seen, got>>

\* The read of the note after the store, with the DeleteIf that follows it: DeleteIf removes only a
\* value equal to the run's own, so no step between the two can make it remove another's.
Check(f) ==
  /\ IF CheckAfterStore
       THEN /\ fpc[f] = "stored"
            /\ IF Changed(f) /\ val = got[f]
                 THEN val' = None /\ filled' = FALSE
                 ELSE UNCHANGED <<val, filled>>
            /\ fpc' = [fpc EXCEPT ![f] = "done"]
       ELSE /\ fpc[f] = "both"
            /\ fpc' = [fpc EXCEPT ![f] = IF Changed(f) THEN "done" ELSE "checked"]
            /\ UNCHANGED <<val, filled>>
  /\ UNCHANGED <<db, note, wpc, kind, cmt, seen, got>>

Next ==
  \/ \E w \in Writers : Commit(w) \/ Note(w) \/ Change(w)
  \/ \E f \in Fills : ReadNote(f) \/ Source(f) \/ StoreValue(f) \/ Check(f)

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ db \in Nat /\ val \in Nat /\ filled \in BOOLEAN /\ note \in {None} \cup Writers \cup {1}
  /\ wpc \in [Writers -> {"idle", "committed", "noted", "changed", "done"}]
  /\ kind \in [Writers -> {"none", "set", "forget"}]
  /\ fpc \in [Fills -> {"idle", "noted", "computed", "both", "checked", "stored", "done"}]

Quiet ==
  /\ \A w \in Writers : wpc[w] \in {"idle", "done"}
  /\ \A f \in Fills : fpc[f] \in {"idle", "done"}

NoStaleFill == Quiet /\ filled => val = db
====
