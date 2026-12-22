---- MODULE MiddlewareCall ----
\* A middleware that runs next.Call on goroutines of its own and returns before they do (ADR 0022).
\* The state a chain runs on is pooled: request 1 gives it back when it is answered, and request 2
\* takes it. Each layer of the chain has one word, the turn it was opened for and whether it is
\* closed, open, or busy with a Call.
\*
\* The promises:
\*   InsideItsRequest   a Call runs the rest of the chain only for the request its Next was made
\*                      for, and only until that request's state is given back
\*   OneCall            the rest of the chain is run by one Call at a time
\*   NoLostWake         a middleware waiting for a Call is woken when the Call has returned
EXTENDS Naturals

CONSTANTS
  Callers,  \* goroutines that hold the Next of request 1, model values
  \* Plants: each is TRUE in the code, and FALSE brings back the bug its guard keeps out.
  EntersInOneStep,  \* a Call compares the layer's word and marks it busy in one step
  ChecksTurn,       \* the word a Call compares holds the turn its Next was made for
  WaitsForCall,     \* a layer closed while busy waits for the Call
  OneAtATime,       \* a layer that is busy admits no other Call
  LeaveWakes        \* a Call that finds its layer closed wakes the middleware

VARIABLES
  turn,    \* the turn the layer's word holds
  word,    \* "closed", "open" or "busy"
  mpc,     \* the chain: serving, waiting, returned or released
  req,     \* the request the pooled state answers: 1 or 2
  gate,    \* the wake of a waiting middleware
  pc       \* pc[g]: idle, checked, inside, waking, refused or left

vars == <<turn, word, mpc, req, gate, pc>>

Init ==
  /\ turn = 1
  /\ word = "open"
  /\ mpc = "serving"
  /\ req = 1
  /\ gate = FALSE
  /\ pc = [g \in Callers |-> "idle"]

Goto(g, label) == pc' = [pc EXCEPT ![g] = label]

Admits ==
  /\ word = "open" \/ (~OneAtATime /\ word = "busy")
  /\ ChecksTurn => turn = 1

\* Next.Call: the compare and swap of the layer's word.
Enter(g) ==
  /\ EntersInOneStep /\ pc[g] = "idle"
  /\ IF Admits
       THEN word' = "busy" /\ Goto(g, "inside")
       ELSE UNCHANGED word /\ Goto(g, "refused")
  /\ UNCHANGED <<turn, mpc, req, gate>>

\* The bug of EntersInOneStep: a look, and then the mark.
Look(g) ==
  /\ ~EntersInOneStep /\ pc[g] = "idle"
  /\ Goto(g, IF Admits THEN "checked" ELSE "refused")
  /\ UNCHANGED <<turn, word, mpc, req, gate>>

Mark(g) ==
  /\ pc[g] = "checked"
  /\ word' = "busy"
  /\ Goto(g, "inside")
  /\ UNCHANGED <<turn, mpc, req, gate>>

\* layer.leave: busy back to open, or, when the layer was closed meanwhile, the wake.
Leave(g) ==
  /\ pc[g] = "inside"
  /\ IF word = "busy" /\ turn = 1
       THEN word' = "open" /\ Goto(g, "left")
       ELSE UNCHANGED word /\ Goto(g, IF LeaveWakes THEN "waking" ELSE "left")
  /\ UNCHANGED <<turn, mpc, req, gate>>

Wake(g) ==
  /\ pc[g] = "waking"
  /\ gate' = TRUE
  /\ Goto(g, "left")
  /\ UNCHANGED <<turn, word, mpc, req>>

\* chainRun.close: the middleware returned. The word is closed, and what it held says whether a
\* Call is inside.
Close ==
  /\ mpc = "serving"
  /\ word' = "closed"
  /\ mpc' = IF word = "busy" /\ WaitsForCall THEN "waiting" ELSE "returned"
  /\ UNCHANGED <<turn, req, gate, pc>>

Woken ==
  /\ mpc = "waiting" /\ gate
  /\ gate' = FALSE
  /\ mpc' = "returned"
  /\ UNCHANGED <<turn, word, req, pc>>

\* chainRun.release: request 1 is answered and its state goes back to the pool.
Release ==
  /\ mpc = "returned" /\ req = 1
  /\ mpc' = "released"
  /\ UNCHANGED <<turn, word, req, gate, pc>>

\* chainRun.open, for the same layer of request 2.
Open2 ==
  /\ mpc = "released"
  /\ req' = 2
  /\ turn' = 2
  /\ word' = "open"
  /\ mpc' = "serving"
  /\ UNCHANGED <<gate, pc>>

Next ==
  \/ \E g \in Callers : Enter(g) \/ Look(g) \/ Mark(g) \/ Leave(g) \/ Wake(g)
  \/ Close \/ Woken \/ Release \/ Open2
  \/ UNCHANGED vars

Spec == Init /\ [][Next]_vars

Inside == {g \in Callers : pc[g] = "inside"}

TypeOK ==
  /\ turn \in 1..2
  /\ word \in {"closed", "open", "busy"}
  /\ mpc \in {"serving", "waiting", "returned", "released"}
  /\ req \in 1..2
  /\ gate \in BOOLEAN
  /\ pc \in [Callers -> {"idle", "checked", "inside", "waking", "refused", "left"}]

InsideItsRequest == Inside # {} => req = 1 /\ mpc \in {"serving", "waiting"}

OneCall == \A g, h \in Inside : g = h

NoLostWake == mpc = "waiting" /\ ~gate => \E g \in Callers : pc[g] \in {"checked", "inside", "waking"}

====
