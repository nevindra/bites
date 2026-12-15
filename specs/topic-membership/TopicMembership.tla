---- MODULE TopicMembership ----
\* One key of a Topics on one instance (ADR 0047, ADR 0081): the sockets in it, the entry each
\* socket keeps to leave it by (which MaxKeysPerSocket counts), a function of Listen, and the key's
\* subscription to the broker. Callers on any goroutine subscribe and unsubscribe any socket, a
\* socket ends on its own, the function comes and goes, and the broker may end the subscription for
\* good, either because it was closed or for a reason a new subscription may outlive.
\*
\* The promises, each read when no call is half way:
\*   EntryIffMember      a socket keeps one entry for the topic when it is in it and none when not
\*   EndedIsNowhere      a socket that has ended is in no topic
\*   JoinedIsSubscribed  a socket in the topic, and not being closed for a broker failure, is in a
\*                       topic whose subscription is live
\*   ListenedIsHeld      a key with a function of Listen has a subscription, live or ended
\*   ListenedHearsAgain  a key with a function whose subscription ended, and not because the broker
\*                       was closed, has a retry waiting
EXTENDS Naturals, FiniteSets

CONSTANTS
  Socks,     \* the sockets, model values
  Callers,   \* the goroutines that call Subscribe and Unsubscribe
  \* Plants: each is TRUE in the code, and FALSE brings back the bug its guard keeps out.
  JoinUnderLock,      \* the topic's map and the socket's entry change under one lock
  EndedRefused,       \* a subscribe of an ended socket takes it out of the map again
  ResubscribeOnJoin,  \* a join replaces a subscription the broker ended for good
  RetryForListeners   \* an ended subscription is retried for the functions of Listen

None == "none"

VARIABLES
  st,       \* st[s]: open or ended
  member,   \* member[s]: s is in the topic's map
  kept,     \* kept[s]: the entries s keeps for the topic
  sub,      \* the broker subscription: none, live or failed (ended for good, not yet replaced)
  failing,  \* the broker's Fail marked the subscription and has not listed the sockets yet
  closing,  \* closing[s]: listed by a failure, so it is being closed
  pc,       \* pc[c]: what caller c does next
  tgt,      \* tgt[c]: the socket caller c's call is about
  heard,    \* a function of Listen is in the topic
  recov,    \* the last failure was not the broker being closed
  armed     \* a retry waits for the subscription that ended

listening == <<heard, recov, armed>>
vars == <<st, member, kept, sub, failing, closing, pc, tgt, heard, recov, armed>>

Init ==
  /\ st = [s \in Socks |-> "open"]
  /\ member = [s \in Socks |-> FALSE]
  /\ kept = [s \in Socks |-> 0]
  /\ sub = "none"
  /\ failing = FALSE
  /\ closing = [s \in Socks |-> FALSE]
  /\ pc = [c \in Callers |-> "idle"]
  /\ tgt = [c \in Callers |-> None]
  /\ heard = FALSE
  /\ recov = FALSE
  /\ armed = FALSE

Goto(c, label) == pc' = [pc EXCEPT ![c] = label]

Members(m) == {s \in Socks : m[s]}

\* topic.sync under its lock: the subscription follows the members and the function.
Synced(m, h, joining) ==
  LET n == Cardinality(Members(m)) + (IF h THEN 1 ELSE 0)
      stopped == IF sub # "none" /\ (n = 0 \/ (joining /\ sub = "failed" /\ ResubscribeOnJoin)) THEN "none" ELSE sub
  IN IF n > 0 /\ stopped = "none" THEN "live" ELSE stopped

Drop(s) == IF kept[s] > 0 THEN [kept EXCEPT ![s] = @ - 1] ELSE kept

\* The socket's Join: one more entry, or, on a socket that has ended, none and out of the map.
JoinOf(s, m) ==
  IF st[s] = "open"
    THEN /\ kept' = [kept EXCEPT ![s] = @ + 1]
         /\ member' = m
    ELSE /\ member' = IF EndedRefused THEN [m EXCEPT ![s] = FALSE] ELSE m
         /\ UNCHANGED kept

\* topic.subscribe up to its unlock: into the map and, under the same lock, into the socket's list.
Subscribe(c, s) ==
  /\ pc[c] = "idle"
  /\ tgt' = [tgt EXCEPT ![c] = s]
  /\ LET m == [member EXCEPT ![s] = TRUE]
     IN IF member[s]
          THEN /\ member' = m /\ UNCHANGED kept /\ Goto(c, "sync")
          ELSE IF JoinUnderLock
          THEN /\ JoinOf(s, m) /\ Goto(c, "sync")
          ELSE /\ member' = m /\ UNCHANGED kept /\ Goto(c, "join")
  /\ UNCHANGED <<st, sub, failing, closing, listening>>

\* The join made after the unlock, which only the planted bug takes.
Join(c) ==
  /\ pc[c] = "join"
  /\ JoinOf(tgt[c], member)
  /\ Goto(c, "sync")
  /\ UNCHANGED <<st, sub, failing, closing, tgt, listening>>

Sync(c) ==
  /\ pc[c] = "sync"
  /\ sub' = Synced(member, heard, TRUE)
  /\ armed' = (armed /\ sub' = "failed")
  /\ Goto(c, "idle")
  /\ UNCHANGED <<st, member, kept, failing, closing, tgt, heard, recov>>

\* topic.unsubscribe up to its unlock: out of the map and, under the same lock, out of the list.
Unsubscribe(c, s) ==
  /\ pc[c] = "idle"
  /\ tgt' = [tgt EXCEPT ![c] = s]
  /\ member' = [member EXCEPT ![s] = FALSE]
  /\ IF member[s] /\ JoinUnderLock
       THEN /\ kept' = Drop(s) /\ Goto(c, "changed")
       ELSE /\ UNCHANGED kept /\ Goto(c, IF member[s] THEN "forget" ELSE "changed")
  /\ UNCHANGED <<st, sub, failing, closing, listening>>

Forget(c) ==
  /\ pc[c] = "forget"
  /\ kept' = Drop(tgt[c])
  /\ Goto(c, "changed")
  /\ UNCHANGED <<st, member, sub, failing, closing, tgt, listening>>

\* topic.changed: a leave never replaces a subscription.
Changed(c) ==
  /\ pc[c] = "changed"
  /\ sub' = Synced(member, heard, FALSE)
  /\ armed' = (armed /\ sub' = "failed")
  /\ Goto(c, "idle")
  /\ UNCHANGED <<st, member, kept, failing, closing, tgt, heard, recov>>

\* WS.end: the socket leaves what it keeps an entry for.
End(s) ==
  /\ st[s] = "open"
  /\ st' = [st EXCEPT ![s] = "ended"]
  /\ IF kept[s] > 0
       THEN LET m == [member EXCEPT ![s] = FALSE]
            IN /\ member' = m /\ kept' = [kept EXCEPT ![s] = 0] /\ sub' = Synced(m, heard, FALSE)
       ELSE UNCHANGED <<member, kept, sub>>
  /\ armed' = (armed /\ sub' = "failed")
  /\ UNCHANGED <<failing, closing, pc, tgt, heard, recov>>

\* topic.listen, its map and its sync taken as one step.
Listen ==
  /\ ~heard
  /\ heard' = TRUE
  /\ sub' = Synced(member, TRUE, TRUE)
  /\ armed' = (armed /\ sub' = "failed")
  /\ UNCHANGED <<st, member, kept, failing, closing, pc, tgt, recov>>

\* The stop Listen returned: a leave.
Unlisten ==
  /\ heard
  /\ heard' = FALSE
  /\ sub' = Synced(member, FALSE, FALSE)
  /\ armed' = (armed /\ sub' = "failed")
  /\ UNCHANGED <<st, member, kept, failing, closing, pc, tgt, recov>>

\* topic.fail: the subscription is marked dead, then the retry is armed and the sockets are listed
\* to be closed. A retry waiting for an earlier subscription finds it replaced and does nothing.
Fail(r) ==
  /\ sub = "live" /\ ~failing
  /\ sub' = "failed"
  /\ failing' = TRUE
  /\ recov' = r
  /\ armed' = FALSE
  /\ UNCHANGED <<st, member, kept, closing, pc, tgt, heard>>

\* topic.retryListeners and topic.closeAll.
List ==
  /\ failing
  /\ closing' = [s \in Socks |-> closing[s] \/ member[s]]
  /\ armed' = (RetryForListeners /\ heard /\ recov /\ sub = "failed")
  /\ failing' = FALSE
  /\ UNCHANGED <<st, member, kept, sub, pc, tgt, heard, recov>>

\* topic.resubscribe, the timer of retryListeners.
Retry ==
  /\ armed /\ ~failing
  /\ armed' = FALSE
  /\ sub' = IF heard /\ sub = "failed" THEN "live" ELSE sub
  /\ UNCHANGED <<st, member, kept, failing, closing, pc, tgt, heard, recov>>

Next ==
  \/ \E c \in Callers, s \in Socks : Subscribe(c, s) \/ Unsubscribe(c, s)
  \/ \E c \in Callers : Join(c) \/ Sync(c) \/ Forget(c) \/ Changed(c)
  \/ \E s \in Socks : End(s)
  \/ Listen \/ Unlisten
  \/ \E r \in BOOLEAN : Fail(r)
  \/ List \/ Retry
  \/ UNCHANGED vars

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ st \in [Socks -> {"open", "ended"}]
  /\ member \in [Socks -> BOOLEAN]
  /\ kept \in [Socks -> 0..Cardinality(Callers)]
  /\ sub \in {"none", "live", "failed"}
  /\ failing \in BOOLEAN
  /\ closing \in [Socks -> BOOLEAN]
  /\ pc \in [Callers -> {"idle", "join", "sync", "forget", "changed"}]
  /\ tgt \in [Callers -> Socks \cup {None}]
  /\ heard \in BOOLEAN
  /\ recov \in BOOLEAN
  /\ armed \in BOOLEAN

Quiet == (\A c \in Callers : pc[c] = "idle") /\ ~failing

EntryIffMember == Quiet => \A s \in Socks : kept[s] = (IF member[s] THEN 1 ELSE 0)

EndedIsNowhere == Quiet => \A s \in Socks : st[s] = "ended" => ~member[s]

JoinedIsSubscribed == Quiet => \A s \in Socks : member[s] /\ ~closing[s] => sub = "live"

ListenedIsHeld == Quiet /\ heard => sub # "none"

ListenedHearsAgain == Quiet /\ heard /\ sub = "failed" /\ recov => armed

====
