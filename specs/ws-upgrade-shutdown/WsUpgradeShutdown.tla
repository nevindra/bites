---- MODULE WsUpgradeShutdown ----
\* A WebSocket handshake that runs beside a Shutdown (ADR 0029). The connection's goroutine makes
\* the connection a WebSocket, writes the 101 and then reads the closing flag. Shutdown sets the
\* flag and then walks the connections once: it counts the WebSockets it finds, sizes the window
\* their Close 1001 is spread over from that count, and tells each to go.
\*
\* The promises:
\*   SeenIsCounted   a socket whose client could read the 101 before the walk is in its count
\*   AllAreTold      once the walk and every handshake are done, every socket was told to go
EXTENDS Naturals

CONSTANTS
  Socks,  \* the handshakes, model values
  \* Plants: each is TRUE in the code, and FALSE brings back the bug its guard keeps out.
  RegisterBeforeWrite,  \* the connection is a WebSocket before the 101 is written
  ReadsFlag             \* a handshake reads the closing flag after the 101

VARIABLES
  pc,          \* pc[s]: the handshake's next step: start, write, register, check or done
  registered,  \* registered[s]: the walk would find s as a WebSocket
  sent,        \* sent[s]: the client can read the 101
  shutting,    \* the closing flag
  walked,      \* Shutdown walked the connections and fixed the window
  counted,     \* counted[s]: the walk counted s
  told,        \* told[s]: s was told to go
  seen         \* history: seen[s] is sent[s] at the walk

vars == <<pc, registered, sent, shutting, walked, counted, told, seen>>

None == [s \in Socks |-> FALSE]

Init ==
  /\ pc = [s \in Socks |-> "start"]
  /\ registered = None
  /\ sent = None
  /\ shutting = FALSE
  /\ walked = FALSE
  /\ counted = None
  /\ told = None
  /\ seen = None

Goto(s, label) == pc' = [pc EXCEPT ![s] = label]

\* c.state.Store(stWS), before the write in the code.
Register(s) ==
  /\ \/ RegisterBeforeWrite /\ pc[s] = "start" /\ Goto(s, "write")
     \/ pc[s] = "register" /\ Goto(s, "check")
  /\ registered' = [registered EXCEPT ![s] = TRUE]
  /\ UNCHANGED <<sent, shutting, walked, counted, told, seen>>

\* The Write of the 101.
Write(s) ==
  /\ \/ RegisterBeforeWrite /\ pc[s] = "write" /\ Goto(s, "check")
     \/ ~RegisterBeforeWrite /\ pc[s] = "start" /\ Goto(s, "register")
  /\ sent' = [sent EXCEPT ![s] = TRUE]
  /\ UNCHANGED <<registered, shutting, walked, counted, told, seen>>

\* The read of the flag after the 101: a socket that opens after the walk tells itself.
Check(s) ==
  /\ pc[s] = "check"
  /\ Goto(s, "done")
  /\ told' = IF ReadsFlag /\ shutting /\ walked THEN [told EXCEPT ![s] = TRUE] ELSE told
  /\ UNCHANGED <<registered, sent, shutting, walked, counted, seen>>

\* stopAccepting.
Stop ==
  /\ ~shutting
  /\ shutting' = TRUE
  /\ UNCHANGED <<pc, registered, sent, walked, counted, told, seen>>

\* The walk of Shutdown, under the server's lock, and the goAway of what it found.
Walk ==
  /\ shutting /\ ~walked
  /\ walked' = TRUE
  /\ counted' = registered
  /\ told' = [s \in Socks |-> told[s] \/ registered[s]]
  /\ seen' = sent
  /\ UNCHANGED <<pc, registered, sent, shutting>>

Next ==
  \/ \E s \in Socks : Register(s) \/ Write(s) \/ Check(s)
  \/ Stop \/ Walk
  \/ UNCHANGED vars

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ pc \in [Socks -> {"start", "write", "register", "check", "done"}]
  /\ registered \in [Socks -> BOOLEAN]
  /\ sent \in [Socks -> BOOLEAN]
  /\ shutting \in BOOLEAN
  /\ walked \in BOOLEAN
  /\ counted \in [Socks -> BOOLEAN]
  /\ told \in [Socks -> BOOLEAN]

SeenIsCounted == \A s \in Socks : seen[s] => counted[s]

AllAreTold == walked /\ (\A s \in Socks : pc[s] = "done") => \A s \in Socks : told[s]

====
