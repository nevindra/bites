---- MODULE TopicOrder ----
\* The queueing of one key's messages on one instance (ADR 0047, ADR 0081): each publisher builds
\* its message, then puts it on the queue of every subscriber of the key, a Socket or an event
\* reader, in any order between them, since engine.Broadcast walks the Sockets with several workers.
\*
\* The promise:
\*   OneOrder   any two subscribers that were both given two messages were given them in one order
\*   NoneTwice  no subscriber is given a message twice
EXTENDS Naturals, Sequences, FiniteSets

CONSTANTS
  Pubs,    \* the goroutines in publishLocal, each with one message, its own name
  Subs,    \* the Sockets and event readers of the key
  \* Plant: TRUE in the code, and FALSE brings back the bug its guard keeps out.
  OrderLock  \* the topic's order lock is held from the first queue to the last

None == "none"

VARIABLES
  pc,      \* pc[p]: built (framed, not queued yet), queueing or done
  todo,    \* todo[p]: the subscribers p has still to give its message
  got,     \* got[s]: the messages queued on s, in order
  holder   \* who holds the order lock, or None

vars == <<pc, todo, got, holder>>

Init ==
  /\ pc = [p \in Pubs |-> "built"]
  /\ todo = [p \in Pubs |-> Subs]
  /\ got = [s \in Subs |-> <<>>]
  /\ holder = None

\* t.order.Lock
Lock(p) ==
  /\ pc[p] = "built"
  /\ OrderLock => holder = None
  /\ holder' = IF OrderLock THEN p ELSE holder
  /\ pc' = [pc EXCEPT ![p] = "queueing"]
  /\ UNCHANGED <<todo, got>>

\* WS.send of one Socket, or EventQueue.Push of one reader
Queue(p, s) ==
  /\ pc[p] = "queueing"
  /\ s \in todo[p]
  /\ got' = [got EXCEPT ![s] = Append(@, p)]
  /\ todo' = [todo EXCEPT ![p] = @ \ {s}]
  /\ UNCHANGED <<pc, holder>>

\* t.order.Unlock
Unlock(p) ==
  /\ pc[p] = "queueing"
  /\ todo[p] = {}
  /\ holder' = IF OrderLock THEN None ELSE holder
  /\ pc' = [pc EXCEPT ![p] = "done"]
  /\ UNCHANGED <<todo, got>>

Next ==
  \/ \E p \in Pubs : Lock(p) \/ Unlock(p)
  \/ \E p \in Pubs, s \in Subs : Queue(p, s)
  \/ UNCHANGED vars

Spec == Init /\ [][Next]_vars

At(s, p) == {i \in 1..Len(got[s]) : got[s][i] = p}

Before(s, p, q) == \E i \in At(s, p), j \in At(s, q) : i < j

TypeOK ==
  /\ pc \in [Pubs -> {"built", "queueing", "done"}]
  /\ todo \in [Pubs -> SUBSET Subs]
  /\ \A s \in Subs : Len(got[s]) <= Cardinality(Pubs)
  /\ holder \in Pubs \cup {None}

OneOrder == \A s, r \in Subs, p, q \in Pubs : Before(s, p, q) => ~Before(r, q, p)

NoneTwice == \A s \in Subs, p \in Pubs : Cardinality(At(s, p)) <= 1

====
