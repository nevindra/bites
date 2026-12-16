---------------------------- MODULE PollerPark ----------------------------
\* Models Linux idle-connection parking, waking, and poller shutdown in bites
\* (ADR 0005, ADR 0096):
\*   internal/engine/park.go:       conn.park, conn.wake, conn.resume
\*   internal/engine/park_linux.go: parkState.control, poller.loop, poller.close
\*
\* Actors:
\*   - Owner goroutine: transitions pk from owned -> parking, registers socket in
\*     epoll via ps.control (incrementing ps.gen under p.mu while holding p.closeMu.RLock),
\*     then CASes pk from parking -> parked and exits (owners 1 -> 0).
\*   - Poller goroutine (p.loop): receives one-shot epoll events carrying (fd, gen),
\*     drops events whose gen != ps.gen, and calls c.wake().
\*   - External waker (idle wheel timer or Shutdown): calls c.wake().
\*   - Poller closer (p.close): marks p.closed, drains p.loop, acquires p.closeMu.Lock,
\*     then closes epfd.
\*
\* Plants (TRUE in the code; FALSE brings back a bug):
\*   - WakeCAS: conn.wake uses CAS(pkParked, pkOwned) so concurrent wakes start at
\*     most one resume goroutine.
\*   - MarkWokenWhileParking: conn.wake uses CAS(pkParking, pkWoken) so a wake during
\*     registration is never lost.
\*   - ParkUsesCAS: conn.park uses CAS(pkParking, pkParked) so a wake that already
\*     marked pkWoken keeps the connection on the registering goroutine.
\*   - CheckGen: poller.loop drops events whose generation != c.ps.gen so a stale
\*     event from an earlier park never wakes a later park.
\*   - CloseMuGuard: poller.close holds p.closeMu.Lock before closing epfd while
\*     parkState.control holds p.closeMu.RLock around EpollCtl.

EXTENDS Naturals

CONSTANTS
    WakeCAS,
    MarkWokenWhileParking,
    ParkUsesCAS,
    CheckGen,
    CloseMuGuard

VARIABLES
    pk,            \* "owned" | "parking" | "parked" | "woken"
    owners,        \* 0..2 (number of goroutines owning the connection)
    parkPC,        \* "idle" | "in_ctl" | "armed"
    gen,           \* 0..2 (ps.gen, up to 2 park cycles)
    armedFor,      \* 0..2 (generation armed in one-shot epoll, 0 = none)
    evQueue,       \* SUBSET {1, 2} (queued epoll events not yet processed by p.loop)
    waker1PC,      \* "idle" | "saw_parked" (poller waker)
    waker2PC,      \* "idle" | "saw_parked" (timer / shutdown waker)
    wakeConsumed,  \* BOOLEAN (a wake arrived while pk = "parking")
    pollerClosed,  \* BOOLEAN (p.closed)
    epfdClosed,    \* BOOLEAN (epfd closed by p.close)
    epollOnClosed, \* BOOLEAN (EpollCtl ran after epfdClosed)
    staleWake      \* BOOLEAN (p.loop accepted an event with g < gen on a parked conn)

vars == <<pk, owners, parkPC, gen, armedFor, evQueue, waker1PC, waker2PC,
          wakeConsumed, pollerClosed, epfdClosed, epollOnClosed, staleWake>>

Init ==
    /\ pk = "owned"
    /\ owners = 1
    /\ parkPC = "idle"
    /\ gen = 0
    /\ armedFor = 0
    /\ evQueue = {}
    /\ waker1PC = "idle"
    /\ waker2PC = "idle"
    /\ wakeConsumed = FALSE
    /\ pollerClosed = FALSE
    /\ epfdClosed = FALSE
    /\ epollOnClosed = FALSE
    /\ staleWake = FALSE

\* Owner begins parking and passes the !p.closed check inside ps.control (under closeMu.RLock).
ParkEnterCtl ==
    /\ pk = "owned"
    /\ owners = 1
    /\ parkPC = "idle"
    /\ gen < 2
    /\ ~pollerClosed
    /\ pk' = "parking"
    /\ parkPC' = "in_ctl"
    /\ gen' = gen + 1
    /\ wakeConsumed' = FALSE
    /\ UNCHANGED <<owners, armedFor, evQueue, waker1PC, waker2PC,
                   pollerClosed, epfdClosed, epollOnClosed, staleWake>>

\* ps.control invokes syscall.EpollCtl(p.epfd, ...) and leaves closeMu.RLock.
ParkEpollCtl ==
    /\ parkPC = "in_ctl"
    /\ epollOnClosed' = (epollOnClosed \/ epfdClosed)
    /\ IF epfdClosed THEN
           \* EpollCtl failed on closed fd: park restores pkOwned and falls back to move().
           /\ pk' = "owned"
           /\ parkPC' = "idle"
           /\ UNCHANGED armedFor
       ELSE
           /\ armedFor' = gen
           /\ parkPC' = "armed"
           /\ UNCHANGED pk
    /\ UNCHANGED <<owners, gen, evQueue, waker1PC, waker2PC,
                   wakeConsumed, pollerClosed, epfdClosed, staleWake>>

\* conn.park finishes by CASing pkParking -> pkParked (or blind store if ~ParkUsesCAS).
ParkCommit ==
    /\ parkPC = "armed"
    /\ IF ParkUsesCAS THEN
           IF pk = "parking" THEN
               /\ pk' = "parked"
               /\ owners' = 0
               /\ UNCHANGED wakeConsumed
           ELSE
               \* Woken during registration (pk = "woken"): registering goroutine keeps ownership.
               /\ pk' = "owned"
               /\ wakeConsumed' = FALSE
               /\ UNCHANGED owners
       ELSE
           /\ pk' = "parked"
           /\ owners' = 0
           /\ UNCHANGED wakeConsumed
    /\ parkPC' = "idle"
    /\ UNCHANGED <<gen, armedFor, evQueue, waker1PC, waker2PC,
                   pollerClosed, epfdClosed, epollOnClosed, staleWake>>

\* Kernel fires the one-shot EPOLLONESHOT event for armedFor.
KernelReady ==
    /\ armedFor > 0
    /\ evQueue' = evQueue \cup {armedFor}
    /\ armedFor' = 0
    /\ UNCHANGED <<pk, owners, parkPC, gen, waker1PC, waker2PC,
                   wakeConsumed, pollerClosed, epfdClosed, epollOnClosed, staleWake>>

\* Poller loop reads event g from EpollWait, checks ps.gen == g, and starts c.wake().
PollerDeliver(g) ==
    /\ g \in evQueue
    /\ waker1PC = "idle"
    /\ ~pollerClosed
    /\ evQueue' = evQueue \ {g}
    /\ IF CheckGen /\ g # gen THEN
           /\ UNCHANGED <<pk, waker1PC, wakeConsumed, staleWake>>
       ELSE
           /\ staleWake' = (staleWake \/ (g < gen /\ pk = "parked"))
           /\ IF pk = "parked" THEN
                  /\ waker1PC' = "saw_parked"
                  /\ UNCHANGED <<pk, wakeConsumed>>
              ELSE IF pk = "parking" THEN
                  /\ pk' = IF MarkWokenWhileParking THEN "woken" ELSE pk
                  /\ wakeConsumed' = TRUE
                  /\ UNCHANGED waker1PC
              ELSE
                  /\ UNCHANGED <<pk, waker1PC, wakeConsumed>>
    /\ UNCHANGED <<owners, parkPC, gen, armedFor, waker2PC,
                   pollerClosed, epfdClosed, epollOnClosed>>

Waker1Commit ==
    /\ waker1PC = "saw_parked"
    /\ IF WakeCAS THEN
           IF pk = "parked" THEN
               /\ pk' = "owned"
               /\ owners' = IF owners < 2 THEN owners + 1 ELSE 2
           ELSE
               /\ UNCHANGED <<pk, owners>>
       ELSE
           /\ pk' = "owned"
           /\ owners' = IF owners < 2 THEN owners + 1 ELSE 2
    /\ waker1PC' = "idle"
    /\ wakeConsumed' = FALSE
    /\ UNCHANGED <<parkPC, gen, armedFor, evQueue, waker2PC,
                   pollerClosed, epfdClosed, epollOnClosed, staleWake>>

\* External waker (idle timeout wheel or Shutdown) calls c.wake().
TimerWakeRead ==
    /\ waker2PC = "idle"
    /\ pk \in {"parking", "parked"}
    /\ IF pk = "parked" THEN
           /\ waker2PC' = "saw_parked"
           /\ UNCHANGED <<pk, wakeConsumed>>
       ELSE
           /\ pk' = IF MarkWokenWhileParking THEN "woken" ELSE pk
           /\ wakeConsumed' = TRUE
           /\ UNCHANGED waker2PC
    /\ UNCHANGED <<owners, parkPC, gen, armedFor, evQueue, waker1PC,
                   pollerClosed, epfdClosed, epollOnClosed, staleWake>>

Waker2Commit ==
    /\ waker2PC = "saw_parked"
    /\ IF WakeCAS THEN
           IF pk = "parked" THEN
               /\ pk' = "owned"
               /\ owners' = IF owners < 2 THEN owners + 1 ELSE 2
           ELSE
               /\ UNCHANGED <<pk, owners>>
       ELSE
           /\ pk' = "owned"
           /\ owners' = IF owners < 2 THEN owners + 1 ELSE 2
    /\ waker2PC' = "idle"
    /\ wakeConsumed' = FALSE
    /\ UNCHANGED <<parkPC, gen, armedFor, evQueue, waker1PC,
                   pollerClosed, epfdClosed, epollOnClosed, staleWake>>

\* Poller shutdown: mark closed, then close epfd (waiting for closeMu.Lock when CloseMuGuard).
PollerMarkClosed ==
    /\ ~pollerClosed
    /\ pollerClosed' = TRUE
    /\ UNCHANGED <<pk, owners, parkPC, gen, armedFor, evQueue, waker1PC, waker2PC,
                   wakeConsumed, epfdClosed, epollOnClosed, staleWake>>

PollerCloseFD ==
    /\ pollerClosed
    /\ ~epfdClosed
    /\ (CloseMuGuard => parkPC # "in_ctl")
    /\ epfdClosed' = TRUE
    /\ UNCHANGED <<pk, owners, parkPC, gen, armedFor, evQueue, waker1PC, waker2PC,
                   wakeConsumed, pollerClosed, epollOnClosed, staleWake>>

Done ==
    /\ epfdClosed
    /\ parkPC = "idle"
    /\ waker1PC = "idle"
    /\ waker2PC = "idle"
    /\ UNCHANGED vars

Next ==
    \/ ParkEnterCtl
    \/ ParkEpollCtl
    \/ ParkCommit
    \/ KernelReady
    \/ \E g \in {1, 2} : PollerDeliver(g)
    \/ Waker1Commit
    \/ TimerWakeRead
    \/ Waker2Commit
    \/ PollerMarkClosed
    \/ PollerCloseFD
    \/ Done

\* --- Invariants ---

\* WakeCAS: at most one goroutine ever owns a connection.
SingleOwner ==
    owners <= 1

\* MarkWokenWhileParking & ParkUsesCAS: a wake arriving during registration never strands the conn parked.
NoLostWake ==
    ~(pk = "parked" /\ owners = 0 /\ wakeConsumed /\ waker1PC = "idle" /\ waker2PC = "idle")

\* CheckGen: an event from an older park generation never wakes a later park.
NoStaleGenWake ==
    ~staleWake

\* CloseMuGuard: EpollCtl is never invoked on an epfd that poller.close already closed.
NoEpollOnClosedFD ==
    ~epollOnClosed

=============================================================================
