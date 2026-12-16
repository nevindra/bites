---------------------------- MODULE AppShutdown ----------------------------
\* Models the Component start and shutdown protocol of bites (ADR 0079):
\*   service.go: App.beginComponents, App.runStarts, lifecycle.markClosed,
\*               App.beforeShutdown, App.stopServices.
\*
\* Actors:
\*   - Starter: runs Start for components 1..N in order; on Start failure marks
\*     beforeOnce done, runs stopServices, then closes startDone.
\*   - Stopper: calls markClosed, waits for startDone (bounded by shutdown ctx),
\*     runs beforeOnce, then runs stopServices in reverse order (stopping only
\*     started components).
\*
\* Plants (TRUE in the code; FALSE brings back a bug):
\*   - WaitOutsideBeforeOnce: beforeShutdown calls waitStart before entering
\*     beforeOnce.Do (FALSE recreates the beforeOnce/startDone deadlock when
\*     Start fails concurrently with Shutdown).
\*   - StopLateStart: runStarts stops a component whose Start returned after
\*     stopServices already set stopTaken = TRUE.
\*   - NoDoubleStop: runStarts leaves ls.started FALSE when stopTaken is already
\*     TRUE, so stopServices does not also stop the late-finishing component.
\*   - ReverseStopOrder: stopServices stops started components in reverse
\*     registration order (N down to 1).
\*   - OnlyStopStarted: stopServices checks ls.started before calling Stop.

EXTENDS Naturals, Sequences

CONSTANTS
    N,                      \* number of components (1..N)
    WaitOutsideBeforeOnce,
    StopLateStart,
    NoDoubleStop,
    ReverseStopOrder,
    OnlyStopStarted

VARIABLES
    startPC,        \* "init" | "starting" | "late_stop" | "fail_before" | "fail_stop" | "done"
    stopPC,         \* "idle" | "wait_start" | "before" | "stopping" | "done"
    nextIdx,        \* next component index for Starter (1..N+1)
    liveCount,      \* len(lc.live) (0..N)
    started,        \* [1..N -> BOOLEAN] ground truth: Start(i) returned nil
    lsStarted,      \* [1..N -> BOOLEAN] ls.started flag visible to stopServices
    stopCount,      \* [1..N -> 0..2] how many times Stop(i) was invoked
    stopOrder,      \* sequence of component indices stopped by stopServices
    stopSnap,       \* snapshot of liveCount taken by stopServices
    stopIdx,        \* current loop cursor of stopServices
    closed,         \* lc.closed
    startDone,      \* close(lc.startDone)
    beforeOwner,    \* "none" | "stopper" | "done"
    stopTaken,      \* lc.stopTaken
    stopDone        \* close(lc.stopDone)

vars == <<startPC, stopPC, nextIdx, liveCount, started, lsStarted, stopCount,
          stopOrder, stopSnap, stopIdx, closed, startDone, beforeOwner,
          stopTaken, stopDone>>

Comps == 1..N

Init ==
    /\ startPC = "init"
    /\ stopPC = "idle"
    /\ nextIdx = 1
    /\ liveCount = 0
    /\ started = [i \in Comps |-> FALSE]
    /\ lsStarted = [i \in Comps |-> FALSE]
    /\ stopCount = [i \in Comps |-> 0]
    /\ stopOrder = <<>>
    /\ stopSnap = 0
    /\ stopIdx = 0
    /\ closed = FALSE
    /\ startDone = FALSE
    /\ beforeOwner = "none"
    /\ stopTaken = FALSE
    /\ stopDone = FALSE

IncStop(i) ==
    [stopCount EXCEPT ![i] = IF @ < 2 THEN @ + 1 ELSE 2]

\* --- Starter actions (beginComponents / runStarts) ---

StartBegin ==
    /\ startPC = "init"
    /\ IF closed THEN
           /\ startDone' = TRUE
           /\ startPC' = "done"
       ELSE
           /\ startPC' = "starting"
           /\ UNCHANGED startDone
    /\ UNCHANGED <<stopPC, nextIdx, liveCount, started, lsStarted, stopCount,
                   stopOrder, stopSnap, stopIdx, closed, beforeOwner,
                   stopTaken, stopDone>>

\* Starter appends nextIdx to lc.live and begins Start(nextIdx), or aborts if closed.
StartEnter ==
    /\ startPC = "starting"
    /\ nextIdx <= N
    /\ liveCount = nextIdx - 1
    /\ IF closed THEN
           /\ startDone' = TRUE
           /\ startPC' = "done"
           /\ UNCHANGED liveCount
       ELSE
           /\ liveCount' = nextIdx
           /\ UNCHANGED <<startPC, startDone>>
    /\ UNCHANGED <<stopPC, nextIdx, started, lsStarted, stopCount, stopOrder,
                   stopSnap, stopIdx, closed, beforeOwner, stopTaken, stopDone>>

\* Start(nextIdx) succeeds; if stopTaken is already true, runStarts enters late_stop
\* (and with NoDoubleStop leaves ls.started FALSE so stopServices does not also stop it).
StartSucceed ==
    /\ startPC = "starting"
    /\ nextIdx <= N
    /\ liveCount = nextIdx
    /\ started' = [started EXCEPT ![nextIdx] = TRUE]
    /\ IF stopTaken THEN
           /\ lsStarted' = IF NoDoubleStop THEN lsStarted
                           ELSE [lsStarted EXCEPT ![nextIdx] = TRUE]
           /\ startPC' = "late_stop"
           /\ UNCHANGED <<nextIdx, startDone>>
       ELSE
           /\ lsStarted' = [lsStarted EXCEPT ![nextIdx] = TRUE]
           /\ nextIdx' = nextIdx + 1
           /\ UNCHANGED <<startDone, startPC>>
    /\ UNCHANGED <<stopPC, liveCount, stopCount, stopOrder, stopSnap, stopIdx,
                   closed, beforeOwner, stopTaken, stopDone>>

\* runStarts stops a late-finishing component itself after observing stopTaken = TRUE.
StartLateStop ==
    /\ startPC = "late_stop"
    /\ stopCount' = IF StopLateStart THEN IncStop(nextIdx) ELSE stopCount
    /\ nextIdx' = nextIdx + 1
    /\ startDone' = TRUE
    /\ startPC' = "done"
    /\ UNCHANGED <<stopPC, liveCount, started, lsStarted, stopOrder, stopSnap,
                   stopIdx, closed, beforeOwner, stopTaken, stopDone>>

\* All N components started.
StartAllDone ==
    /\ startPC = "starting"
    /\ nextIdx = N + 1
    /\ startDone' = TRUE
    /\ startPC' = "done"
    /\ UNCHANGED <<stopPC, nextIdx, liveCount, started, lsStarted, stopCount,
                   stopOrder, stopSnap, stopIdx, closed, beforeOwner,
                   stopTaken, stopDone>>

\* Start(nextIdx) fails: must skip beforeOnce, stop already-started components, then close startDone.
StartFail ==
    /\ startPC = "starting"
    /\ nextIdx <= N
    /\ liveCount = nextIdx
    /\ startPC' = "fail_before"
    /\ UNCHANGED <<stopPC, nextIdx, liveCount, started, lsStarted, stopCount,
                   stopOrder, stopSnap, stopIdx, closed, startDone,
                   beforeOwner, stopTaken, stopDone>>

\* Starter executes lc.beforeOnce.Do(func(){}) on failure.
StarterTakeBeforeOnce ==
    /\ startPC = "fail_before"
    /\ beforeOwner \in {"none", "done"}
    /\ beforeOwner' = "done"
    /\ startPC' = "fail_stop"
    /\ UNCHANGED <<stopPC, nextIdx, liveCount, started, lsStarted, stopCount,
                   stopOrder, stopSnap, stopIdx, closed, startDone,
                   stopTaken, stopDone>>

\* Starter acquires stopOnce on failure (if stopper has not taken it yet).
StarterStopBegin ==
    /\ startPC = "fail_stop"
    /\ ~stopTaken
    /\ stopTaken' = TRUE
    /\ stopSnap' = liveCount
    /\ stopIdx' = IF ReverseStopOrder THEN liveCount ELSE 1
    /\ UNCHANGED <<startPC, stopPC, nextIdx, liveCount, started, lsStarted,
                   stopCount, stopOrder, closed, startDone, beforeOwner, stopDone>>

StarterStopStep ==
    /\ startPC = "fail_stop"
    /\ stopTaken
    /\ ~stopDone
    /\ stopPC # "stopping"
    /\ stopIdx >= 1 /\ stopIdx <= stopSnap
    /\ LET i == stopIdx
           shouldStop == IF OnlyStopStarted THEN lsStarted[i] ELSE TRUE
       IN
       /\ IF shouldStop THEN
              /\ stopCount' = IncStop(i)
              /\ stopOrder' = Append(stopOrder, i)
          ELSE
              /\ UNCHANGED <<stopCount, stopOrder>>
       /\ stopIdx' = IF ReverseStopOrder THEN stopIdx - 1 ELSE stopIdx + 1
    /\ UNCHANGED <<startPC, stopPC, nextIdx, liveCount, started, lsStarted,
                   stopSnap, closed, startDone, beforeOwner, stopTaken, stopDone>>

StarterStopFinish ==
    /\ startPC = "fail_stop"
    /\ stopTaken
    /\ (stopDone \/ ((stopIdx < 1 \/ stopIdx > stopSnap) /\ stopPC # "stopping"))
    /\ stopDone' = TRUE
    /\ startDone' = TRUE
    /\ startPC' = "done"
    /\ UNCHANGED <<stopPC, nextIdx, liveCount, started, lsStarted, stopCount,
                   stopOrder, stopSnap, stopIdx, closed, beforeOwner, stopTaken>>

\* --- Stopper actions (Shutdown: beforeShutdown + stopServices) ---

StopCall ==
    /\ stopPC = "idle"
    /\ closed' = TRUE
    /\ IF WaitOutsideBeforeOnce THEN
           /\ stopPC' = "wait_start"
           /\ UNCHANGED beforeOwner
       ELSE
           \* Buggy order: enters beforeOnce BEFORE waiting on startDone!
           /\ beforeOwner \in {"none", "done"}
           /\ beforeOwner' = IF beforeOwner = "none" THEN "stopper" ELSE "done"
           /\ stopPC' = "wait_start"
    /\ UNCHANGED <<startPC, nextIdx, liveCount, started, lsStarted, stopCount,
                   stopOrder, stopSnap, stopIdx, startDone, stopTaken, stopDone>>

\* Stopper waits for startDone (or proceeds if start has not begun yet).
StopWaitDone ==
    /\ stopPC = "wait_start"
    /\ (startDone \/ startPC = "init")
    /\ IF WaitOutsideBeforeOnce THEN
           /\ beforeOwner \in {"none", "done"}
           /\ beforeOwner' = "done"
       ELSE
           /\ beforeOwner' = "done"
    /\ stopPC' = "before"
    /\ UNCHANGED <<startPC, nextIdx, liveCount, started, lsStarted, stopCount,
                   stopOrder, stopSnap, stopIdx, closed, startDone,
                   stopTaken, stopDone>>

\* Stopper's waitStart(ctx) returns early while Start(nextIdx) is still in flight.
StopWaitEarly ==
    /\ stopPC = "wait_start"
    /\ WaitOutsideBeforeOnce
    /\ startPC = "starting"
    /\ liveCount = nextIdx
    /\ beforeOwner \in {"none", "done"}
    /\ beforeOwner' = "done"
    /\ stopPC' = "before"
    /\ UNCHANGED <<startPC, nextIdx, liveCount, started, lsStarted, stopCount,
                   stopOrder, stopSnap, stopIdx, closed, startDone,
                   stopTaken, stopDone>>

StopEnterStopServices ==
    /\ stopPC = "before"
    /\ IF stopTaken THEN
           /\ stopDone
           /\ stopPC' = "done"
           /\ UNCHANGED <<stopTaken, stopSnap, stopIdx>>
       ELSE
           /\ stopTaken' = TRUE
           /\ stopSnap' = liveCount
           /\ stopIdx' = IF ReverseStopOrder THEN liveCount ELSE 1
           /\ stopPC' = "stopping"
    /\ UNCHANGED <<startPC, nextIdx, liveCount, started, lsStarted, stopCount,
                   stopOrder, closed, startDone, beforeOwner, stopDone>>

StopperStopStep ==
    /\ stopPC = "stopping"
    /\ ~stopDone
    /\ stopIdx >= 1 /\ stopIdx <= stopSnap
    /\ LET i == stopIdx
           shouldStop == IF OnlyStopStarted THEN lsStarted[i] ELSE TRUE
       IN
       /\ IF shouldStop THEN
              /\ stopCount' = IncStop(i)
              /\ stopOrder' = Append(stopOrder, i)
          ELSE
              /\ UNCHANGED <<stopCount, stopOrder>>
       /\ stopIdx' = IF ReverseStopOrder THEN stopIdx - 1 ELSE stopIdx + 1
    /\ UNCHANGED <<startPC, stopPC, nextIdx, liveCount, started, lsStarted,
                   stopSnap, closed, startDone, beforeOwner, stopTaken, stopDone>>

StopperStopFinish ==
    /\ stopPC = "stopping"
    /\ (stopIdx < 1 \/ stopIdx > stopSnap)
    /\ stopDone' = TRUE
    /\ stopPC' = "done"
    /\ UNCHANGED <<startPC, nextIdx, liveCount, started, lsStarted, stopCount,
                   stopOrder, stopSnap, stopIdx, closed, startDone,
                   beforeOwner, stopTaken>>

Done ==
    /\ startPC = "done"
    /\ stopPC = "done"
    /\ UNCHANGED vars

Next ==
    \/ StartBegin
    \/ StartEnter
    \/ StartSucceed
    \/ StartLateStop
    \/ StartAllDone
    \/ StartFail
    \/ StarterTakeBeforeOnce
    \/ StarterStopBegin
    \/ StarterStopStep
    \/ StarterStopFinish
    \/ StopCall
    \/ StopWaitDone
    \/ StopWaitEarly
    \/ StopEnterStopServices
    \/ StopperStopStep
    \/ StopperStopFinish
    \/ Done

\* --- Invariants ---

\* No component that never finished Start is ever passed to Stop.
NeverStopUnstarted ==
    \A i \in Comps : stopCount[i] > 0 => started[i]

\* No component is stopped more than once.
StoppedAtMostOnce ==
    \A i \in Comps : stopCount[i] <= 1

\* Every started component is stopped once both Starter and Stopper finish.
StartedIsStopped ==
    (startPC = "done" /\ stopPC = "done") =>
        \A i \in Comps : started[i] => stopCount[i] >= 1

\* stopServices stops components in strict reverse registration order.
StoppedInReverseOrder ==
    \A a, b \in 1..Len(stopOrder) : a < b => stopOrder[a] > stopOrder[b]

\* WaitOutsideBeforeOnce: Starter never blocks on beforeOnce while Stopper holds it waiting on startDone.
NoBeforeOnceDeadlock ==
    ~(startPC = "fail_before" /\ stopPC = "wait_start" /\ beforeOwner = "stopper")

=============================================================================
