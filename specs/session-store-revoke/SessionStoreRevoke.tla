---- MODULE SessionStoreRevoke ----
\* A Renew of a session beside a DeleteOwner that revokes its owner, a Save that moves the old id to
\* another owner and a Touch, on one table shared by instances, under READ COMMITTED (ADR 0056,
\* ADR 0082).
EXTENDS Naturals, FiniteSets

CONSTANTS
  RenewLocks,        \* Renew takes the advisory lock of the owners before it looks at old
  RevokeLocks,       \* DeleteOwner takes the advisory lock of the owner before it deletes
  RenewChecksOld,    \* Renew writes id only when the statement that writes it finds old live
  TouchOnlyUpdates   \* Touch moves a row that is there and never makes one

Owners == {"a", "b"}
Ids == {"old", "new"}
Values == Owners \cup {"none", "anon"}

VARIABLES
  row,         \* the committed owner of each id, "none" for no row
  by,          \* what wrote each committed row: "save" or "renew"
  lock,        \* who holds each owner's advisory lock: "free", "renew" or "revoke"
  renew,       \* the Renew: its step, the new owner, the owner it read of old, what it answered
  revoke,      \* the DeleteOwner: its step, the owner, the id kept, the rows of its snapshot and deleted
  saved,       \* the Save has run
  touched,     \* the Touch has run
  revoked,     \* ids a committed DeleteOwner deleted and no Save wrote since
  survivor,    \* a DeleteOwner committed while a row its owner's Renew had written stayed live
  fromRevoked  \* a Renew committed a row made from a session a committed DeleteOwner had ended

vars == <<row, by, lock, renew, revoke, saved, touched, revoked, survivor, fromRevoked>>

Init ==
  /\ row = [i \in Ids |-> IF i = "old" THEN "a" ELSE "none"]
  /\ by = [i \in Ids |-> "save"]
  /\ lock = [o \in Owners |-> "free"]
  /\ renew = [pc |-> "idle", owner |-> "a", read |-> "none", kept |-> "none"]
  /\ revoke = [pc |-> "idle", owner |-> "a", keep |-> "none", snap |-> {}, held |-> {}]
  /\ saved = FALSE
  /\ touched = FALSE
  /\ revoked = {}
  /\ survivor = FALSE
  /\ fromRevoked = FALSE

\* The owners a Renew locks: the new one, and the one the old row had when the statement read it.
RenewKeys == {renew.owner} \cup (IF renew.read \in Owners THEN {renew.read} ELSE {})

\* The row lock of old: FOR SHARE, held by a Renew from its check to its commit; a delete not yet
\* committed holds it too.
Shared(i) == i = "old" /\ renew.pc = "checked"
Deleting(i) == revoke.pc = "deleted" /\ i \in revoke.held

\* Renew is a transaction begun on the pool: a statement that reads old's owner and takes the locks
\* (RenewRead, then RenewLock: the read happens before the wait), a statement that checks old and
\* inserts (RenewCheck), and the commit.
RenewRead ==
  /\ renew.pc = "idle"
  /\ \E o \in Owners:
       renew' = [renew EXCEPT !.pc = "read", !.owner = o, !.read = row["old"]]
  /\ UNCHANGED <<row, by, lock, revoke, saved, touched, revoked, survivor, fromRevoked>>

RenewLock ==
  /\ renew.pc = "read"
  /\ RenewLocks => \A o \in RenewKeys: lock[o] = "free"
  /\ lock' = IF RenewLocks THEN [o \in Owners |-> IF o \in RenewKeys THEN "renew" ELSE lock[o]] ELSE lock
  /\ renew' = [renew EXCEPT !.pc = "locked"]
  /\ UNCHANGED <<row, by, revoke, saved, touched, revoked, survivor, fromRevoked>>

Unlock(who) == [o \in Owners |-> IF lock[o] = who THEN "free" ELSE lock[o]]

RenewCheck ==
  /\ renew.pc = "locked"
  /\ ~Deleting("old")                    \* FOR SHARE waits for a delete of old that is not committed
  /\ IF RenewChecksOld /\ row["old"] = "none"
       THEN /\ renew' = [renew EXCEPT !.pc = "done", !.kept = "no"]
            /\ lock' = Unlock("renew")
       ELSE /\ renew' = [renew EXCEPT !.pc = "checked"]
            /\ UNCHANGED lock
  /\ UNCHANGED <<row, by, revoke, saved, touched, revoked, survivor, fromRevoked>>

RenewCommit ==
  /\ renew.pc = "checked"
  /\ row' = [row EXCEPT !["new"] = renew.owner]
  /\ by' = [by EXCEPT !["new"] = "renew"]
  /\ fromRevoked' = (fromRevoked \/ "old" \in revoked)
  /\ renew' = [renew EXCEPT !.pc = "done", !.kept = "yes"]
  /\ lock' = Unlock("renew")
  /\ UNCHANGED <<revoke, saved, touched, revoked, survivor>>

\* DeleteOwner is a transaction too: the lock, then the DELETE, whose snapshot is taken as it starts
\* (RevokeStart) and which waits for the row locks of the rows in it (RevokeDelete, re-reading each as
\* Postgres does), and the commit. keep is the id a RevokeOthers keeps.
RevokeLock ==
  /\ revoke.pc = "idle"
  /\ \E o \in Owners, k \in {"none", "old"}:
       /\ RevokeLocks => lock[o] = "free"
       /\ lock' = IF RevokeLocks THEN [lock EXCEPT ![o] = "revoke"] ELSE lock
       /\ revoke' = [revoke EXCEPT !.pc = "locked", !.owner = o, !.keep = k]
  /\ UNCHANGED <<row, by, renew, saved, touched, revoked, survivor, fromRevoked>>

RevokeStart ==
  /\ revoke.pc = "locked"
  /\ revoke' = [revoke EXCEPT !.pc = "deleting", !.snap = {i \in Ids: row[i] = revoke.owner /\ i /= revoke.keep}]
  /\ UNCHANGED <<row, by, lock, renew, saved, touched, revoked, survivor, fromRevoked>>

RevokeDelete ==
  /\ revoke.pc = "deleting"
  /\ \A i \in revoke.snap: ~Shared(i)
  /\ revoke' = [revoke EXCEPT !.pc = "deleted", !.held = {i \in revoke.snap: row[i] = revoke.owner}]
  /\ UNCHANGED <<row, by, lock, renew, saved, touched, revoked, survivor, fromRevoked>>

RevokeCommit ==
  /\ revoke.pc = "deleted"
  /\ row' = [i \in Ids |-> IF i \in revoke.held THEN "none" ELSE row[i]]
  /\ revoked' = revoked \cup revoke.held
  /\ survivor' = (survivor \/ \E i \in Ids \ revoke.held:
                    row[i] = revoke.owner /\ by[i] = "renew" /\ i /= revoke.keep)
  /\ revoke' = [revoke EXCEPT !.pc = "done", !.held = {}]
  /\ lock' = Unlock("revoke")
  /\ UNCHANGED <<by, renew, saved, touched, fromRevoked>>

\* A Save of the old id by another request: one statement, committed at once, that waits for a row
\* lock. It inserts old again when it is gone: the later of a revocation and a Save wins (ADR 0056).
Save ==
  /\ ~saved
  /\ ~Shared("old")
  /\ ~Deleting("old")
  /\ \E o \in Owners:
       row' = [row EXCEPT !["old"] = o]
  /\ by' = [by EXCEPT !["old"] = "save"]
  /\ revoked' = revoked \ {"old"}
  /\ saved' = TRUE
  /\ UNCHANGED <<lock, renew, revoke, touched, survivor, fromRevoked>>

\* A Touch of either id by a request that loaded it: it moves the expiry, which is not modelled, of
\* a row that is there.
Touch ==
  /\ ~touched
  /\ \E i \in Ids:
       /\ ~Shared(i)
       /\ ~Deleting(i)
       /\ row' = IF TouchOnlyUpdates \/ row[i] /= "none" THEN row ELSE [row EXCEPT ![i] = "anon"]
  /\ touched' = TRUE
  /\ UNCHANGED <<by, lock, renew, revoke, saved, revoked, survivor, fromRevoked>>

Next ==
  \/ RenewRead \/ RenewLock \/ RenewCheck \/ RenewCommit
  \/ RevokeLock \/ RevokeStart \/ RevokeDelete \/ RevokeCommit
  \/ Save \/ Touch

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ row \in [Ids -> Values]
  /\ by \in [Ids -> {"save", "renew"}]
  /\ lock \in [Owners -> {"free", "renew", "revoke"}]
  /\ renew.pc \in {"idle", "read", "locked", "checked", "done"}
  /\ revoke.pc \in {"idle", "locked", "deleting", "deleted", "done"}

\* A committed DeleteOwner leaves no session a Renew made for that owner.
NoRenewedSurvivor == ~survivor
\* A Renew never makes a session from one a committed DeleteOwner ended.
NoRenewFromRevoked == ~fromRevoked
\* What a DeleteOwner ended stays ended until a Save writes it again.
RevokedStaysRevoked == \A i \in revoked: row[i] = "none"
====
