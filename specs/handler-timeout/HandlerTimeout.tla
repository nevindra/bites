---------------------------- MODULE HandlerTimeout ----------------------------
\* Models the two handler deadline mechanisms of bites (ADR 0032, ADR 0049, ADR 0096):
\*   1. bites.Timeout middleware and pooled deadline timer:
\*        run.go: newTimeout, deadline.expire, App.lateKept
\*        internal/reqctx/reqctx.go: Ctx.SetExternalDue
\*   2. Default Limits.HandlerTimeout engine watchdog:
\*        internal/engine/due.go: Exchange.SetDue, Exchange.EndDue, Server.dueWake, Server.expireDue
\*        internal/reqctx/reqctx.go: Ctx.SetDue, Ctx.EndDue, Ctx.Expire
\*
\* Plants (TRUE in the code; FALSE brings back a bug):
\*   - StopBeforePool: newTimeout returns a deadline to its sync.Pool only when
\*     dl.timer.Stop() returns TRUE (no expire callback in flight).
\*   - KeepLateSuccess: lateKept keeps a 2xx/3xx non-stream response returned
\*     after Timeout fired instead of replacing it with 503.
\*   - ExternalFlagFirst: Ctx.SetExternalDue sets stExternalDue before storing
\*     c.due so the engine watchdog's Expire never expires an external Timeout.
\*   - ExpireReadsDueFirst: Ctx.Expire reads c.due before stExternalDue, so a due
\*     that SetExternalDue stored between the two reads is never taken for the
\*     engine's own.
\*   - ExpireUsesCAS: Ctx.Expire uses CompareAndSwap on c.due so Expire and
\*     EndDue agree on whether the request timed out.
\*   - WatchdogStoreBeforeLoad: Exchange.SetDue stores c.due before checking
\*     wd.armed while Server.dueWake clears wd.armed before walking c.due.

EXTENDS Naturals

CONSTANTS
    StopBeforePool,
    KeepLateSuccess,
    ExternalFlagFirst,
    ExpireReadsDueFirst,
    ExpireUsesCAS,
    WatchdogStoreBeforeLoad

VARIABLES
    mode,           \* "timeout" | "watchdog"
    \* --- timeout mode ---
    tPC,            \* "req1_init" | "req1_ext1" | "req1_armed" | "req1_done" | "req2_armed"
    dlSt,           \* "armed" | "done" | "fired"
    dlCtx,          \* 0 | 1 | 2
    timer1,         \* "off" | "armed" | "running" | "done"
    pooled,         \* BOOLEAN
    extFlag,        \* BOOLEAN (c.state & stExternalDue)
    extDue,         \* BOOLEAN (c.due != 0 on req 1)
    req1HandlerRes, \* "none" | "ok" | "err"
    req1Outcome,    \* "none" | "ok" | "err" | "503"
    ctxCancelled,   \* [1..2 -> BOOLEAN]
    watchdogHitExt, \* BOOLEAN (Expire fired the due of an external Timeout)
    prPC,           \* "idle" | "read" | "commit" (one Ctx.Expire of request 1)
    \* --- watchdog mode ---
    wPC,            \* "init" | "step1" | "armed" | "ended"
    dueVal,         \* "zero" | "due" | "fired"
    wdArmed,        \* BOOLEAN
    sawArmed,       \* BOOLEAN (loaded wd.armed when ~WatchdogStoreBeforeLoad)
    wdPC,           \* "idle" | "walking" | "inspected"
    wdSawDue,       \* BOOLEAN
    wdReadDue,      \* BOOLEAN
    dueReached,     \* BOOLEAN
    endSawLate,     \* BOOLEAN
    wCtxCancelled   \* BOOLEAN

timeoutVars == <<tPC, dlSt, dlCtx, timer1, pooled, extFlag, extDue,
                 req1HandlerRes, req1Outcome, ctxCancelled, watchdogHitExt, prPC>>
watchdogVars == <<wPC, dueVal, wdArmed, sawArmed, wdPC, wdSawDue, wdReadDue,
                  dueReached, endSawLate, wCtxCancelled>>
vars == <<mode, tPC, dlSt, dlCtx, timer1, pooled, extFlag, extDue,
          req1HandlerRes, req1Outcome, ctxCancelled, watchdogHitExt, prPC,
          wPC, dueVal, wdArmed, sawArmed, wdPC, wdSawDue, wdReadDue,
          dueReached, endSawLate, wCtxCancelled>>

Init ==
    /\ mode \in {"timeout", "watchdog"}
    /\ tPC = "req1_init"
    /\ dlSt = "armed"
    /\ dlCtx = 0
    /\ timer1 = "off"
    /\ pooled = FALSE
    /\ extFlag = FALSE
    /\ extDue = FALSE
    /\ req1HandlerRes = "none"
    /\ req1Outcome = "none"
    /\ ctxCancelled = [i \in 1..2 |-> FALSE]
    /\ watchdogHitExt = FALSE
    /\ prPC = "idle"
    /\ wPC = "init"
    /\ dueVal = "zero"
    /\ wdArmed \in IF mode = "watchdog" THEN {FALSE, TRUE} ELSE {FALSE}
    /\ sawArmed = FALSE
    /\ wdPC = "idle"
    /\ wdSawDue = FALSE
    /\ wdReadDue = FALSE
    /\ dueReached = FALSE
    /\ endSawLate = FALSE
    /\ wCtxCancelled = FALSE

\* ================= Mode 1: bites.Timeout + pooled deadline =================

\* SetExternalDue step 1: with ExternalFlagFirst sets stExternalDue first; otherwise stores c.due first.
T_ExtStep1 ==
    /\ mode = "timeout"
    /\ tPC = "req1_init"
    /\ IF ExternalFlagFirst THEN
           /\ extFlag' = TRUE
           /\ UNCHANGED extDue
       ELSE
           /\ extDue' = TRUE
           /\ UNCHANGED extFlag
    /\ tPC' = "req1_ext1"
    /\ UNCHANGED <<mode, dlSt, dlCtx, timer1, pooled, req1HandlerRes,
                   req1Outcome, ctxCancelled, watchdogHitExt, prPC, watchdogVars>>

\* SetExternalDue step 2 + arm deadline timer for request 1.
T_ExtStep2 ==
    /\ mode = "timeout"
    /\ tPC = "req1_ext1"
    /\ extFlag' = TRUE
    /\ extDue' = TRUE
    /\ dlSt' = "armed"
    /\ dlCtx' = 1
    /\ timer1' = "armed"
    /\ tPC' = "req1_armed"
    /\ UNCHANGED <<mode, pooled, req1HandlerRes, req1Outcome, ctxCancelled,
                   watchdogHitExt, prPC, watchdogVars>>

\* Engine watchdog's Ctx.Expire of request 1, in the three steps the code makes: it reads one of
\* c.due and stExternalDue, then the other, then claims c.due with a CAS. A read that ends the
\* call changes nothing.
T_ExpireRead1 ==
    /\ mode = "timeout"
    /\ prPC = "idle"
    /\ ~watchdogHitExt
    /\ IF ExpireReadsDueFirst THEN extDue ELSE ~extFlag
    /\ prPC' = "read"
    /\ UNCHANGED <<mode, tPC, dlSt, dlCtx, timer1, pooled, extFlag, extDue,
                   req1HandlerRes, req1Outcome, ctxCancelled, watchdogHitExt,
                   watchdogVars>>

T_ExpireRead2 ==
    /\ mode = "timeout"
    /\ prPC = "read"
    /\ prPC' = IF (IF ExpireReadsDueFirst THEN ~extFlag ELSE extDue)
               THEN "commit" ELSE "idle"
    /\ UNCHANGED <<mode, tPC, dlSt, dlCtx, timer1, pooled, extFlag, extDue,
                   req1HandlerRes, req1Outcome, ctxCancelled, watchdogHitExt,
                   watchdogVars>>

\* The CAS wins only while c.due still holds what was read.
T_ExpireCommit ==
    /\ mode = "timeout"
    /\ prPC = "commit"
    /\ prPC' = "idle"
    /\ watchdogHitExt' = extDue
    /\ UNCHANGED <<mode, tPC, dlSt, dlCtx, timer1, pooled, extFlag, extDue,
                   req1HandlerRes, req1Outcome, ctxCancelled, watchdogVars>>

\* Request 1's timer fires and schedules dl.expire (so timer.Stop() will return FALSE).
T_TimerTrigger ==
    /\ mode = "timeout"
    /\ timer1 = "armed"
    /\ timer1' = "running"
    /\ UNCHANGED <<mode, tPC, dlSt, dlCtx, pooled, extFlag, extDue,
                   req1HandlerRes, req1Outcome, ctxCancelled, watchdogHitExt,
                   prPC, watchdogVars>>

\* dl.expire executes its CAS and cancels dl.ctx if it wins.
T_TimerExpire ==
    /\ mode = "timeout"
    /\ timer1 = "running"
    /\ IF dlSt = "armed" THEN
           /\ dlSt' = "fired"
           /\ ctxCancelled' = [ctxCancelled EXCEPT ![dlCtx] = TRUE]
       ELSE
           /\ UNCHANGED <<dlSt, ctxCancelled>>
    /\ timer1' = "done"
    /\ UNCHANGED <<mode, tPC, dlCtx, pooled, extFlag, extDue, req1HandlerRes,
                   req1Outcome, watchdogHitExt, prPC, watchdogVars>>

\* Request 1's handler finishes with hRes ("ok" = 2xx/3xx non-stream, "err" = error/4xx/stream).
T_Req1Return(hRes) ==
    /\ mode = "timeout"
    /\ tPC = "req1_armed"
    /\ req1HandlerRes' = hRes
    /\ extDue' = FALSE
    /\ extFlag' = FALSE
    /\ IF dlSt = "armed" THEN
           /\ dlSt' = "done"
           /\ req1Outcome' = hRes
           /\ LET stopped == (timer1 = "armed") IN
              /\ timer1' = IF stopped THEN "off" ELSE timer1
              /\ pooled' = IF StopBeforePool THEN stopped ELSE TRUE
       ELSE
           /\ UNCHANGED <<dlSt, timer1>>
           /\ req1Outcome' = IF hRes = "ok" /\ KeepLateSuccess THEN "ok" ELSE "503"
           /\ pooled' = FALSE
    /\ tPC' = "req1_done"
    /\ UNCHANGED <<mode, dlCtx, ctxCancelled, watchdogHitExt, prPC, watchdogVars>>

\* Request 2 pulls the same deadline struct from sync.Pool and arms it for req 2.
T_Req2Reuse ==
    /\ mode = "timeout"
    /\ tPC = "req1_done"
    /\ pooled
    /\ dlSt' = "armed"
    /\ dlCtx' = 2
    /\ tPC' = "req2_armed"
    /\ UNCHANGED <<mode, timer1, pooled, extFlag, extDue, req1HandlerRes,
                   req1Outcome, ctxCancelled, watchdogHitExt, prPC, watchdogVars>>

T_Done ==
    /\ mode = "timeout"
    /\ (tPC = "req2_armed" \/ (tPC = "req1_done" /\ ~pooled))
    /\ timer1 \in {"off", "done"}
    /\ UNCHANGED vars

\* ================= Mode 2: engine watchdog (SetDue / EndDue / dueWake) =================

W_SetDue1 ==
    /\ mode = "watchdog"
    /\ wPC = "init"
    /\ IF WatchdogStoreBeforeLoad THEN
           /\ dueVal' = "due"
           /\ UNCHANGED sawArmed
       ELSE
           /\ sawArmed' = wdArmed
           /\ UNCHANGED dueVal
    /\ wPC' = "step1"
    /\ UNCHANGED <<mode, timeoutVars, wdArmed, wdPC, wdSawDue, wdReadDue,
                   dueReached, endSawLate, wCtxCancelled>>

W_SetDue2 ==
    /\ mode = "watchdog"
    /\ wPC = "step1"
    /\ IF WatchdogStoreBeforeLoad THEN
           /\ wdArmed' = TRUE
           /\ UNCHANGED dueVal
       ELSE
           /\ dueVal' = "due"
           /\ wdArmed' = IF ~sawArmed THEN TRUE ELSE wdArmed
    /\ wPC' = "armed"
    /\ UNCHANGED <<mode, timeoutVars, sawArmed, wdPC, wdSawDue, wdReadDue,
                   dueReached, endSawLate, wCtxCancelled>>

W_Tick ==
    /\ mode = "watchdog"
    /\ wPC = "armed"
    /\ ~dueReached
    /\ dueReached' = TRUE
    /\ UNCHANGED <<mode, timeoutVars, wPC, dueVal, wdArmed, sawArmed, wdPC,
                   wdSawDue, wdReadDue, endSawLate, wCtxCancelled>>

W_WakeStart ==
    /\ mode = "watchdog"
    /\ wdPC = "idle"
    /\ wdArmed
    /\ wdArmed' = FALSE
    /\ wdPC' = "walking"
    /\ wdSawDue' = FALSE
    /\ wdReadDue' = FALSE
    /\ UNCHANGED <<mode, timeoutVars, wPC, dueVal, sawArmed, dueReached,
                   endSawLate, wCtxCancelled>>

\* Watchdog inspects c.due before deadline is reached (or when empty/already fired).
W_WalkInspect ==
    /\ mode = "watchdog"
    /\ wdPC = "walking"
    /\ ~wdReadDue
    /\ (dueVal # "due" \/ ~dueReached)
    /\ wdSawDue' = (dueVal = "due")
    /\ wdPC' = "inspected"
    /\ UNCHANGED <<mode, timeoutVars, wPC, dueVal, wdArmed, sawArmed,
                   wdReadDue, dueReached, endSawLate, wCtxCancelled>>

\* Watchdog reads dueVal = "due" after dueReached, right before CAS / write.
W_ExpireRead ==
    /\ mode = "watchdog"
    /\ wdPC = "walking"
    /\ dueReached
    /\ ~wdReadDue
    /\ dueVal = "due"
    /\ wdReadDue' = TRUE
    /\ UNCHANGED <<mode, timeoutVars, wPC, dueVal, wdArmed, sawArmed, wdPC,
                   wdSawDue, dueReached, endSawLate, wCtxCancelled>>

\* Watchdog executes CAS (or blind write if ~ExpireUsesCAS) and cancels ctx on win.
W_ExpireCommit ==
    /\ mode = "watchdog"
    /\ wdPC = "walking"
    /\ wdReadDue
    /\ IF ExpireUsesCAS THEN
           IF dueVal = "due" THEN
               /\ dueVal' = "fired"
               /\ wCtxCancelled' = TRUE
           ELSE
               /\ UNCHANGED <<dueVal, wCtxCancelled>>
       ELSE
           /\ dueVal' = "fired"
           /\ wCtxCancelled' = TRUE
    /\ wdSawDue' = FALSE
    /\ wdReadDue' = FALSE
    /\ wdPC' = "inspected"
    /\ UNCHANGED <<mode, timeoutVars, wPC, wdArmed, sawArmed, dueReached, endSawLate>>

W_WalkFinish ==
    /\ mode = "watchdog"
    /\ wdPC = "inspected"
    /\ wdArmed' = IF wdSawDue THEN TRUE ELSE wdArmed
    /\ wdPC' = "idle"
    /\ UNCHANGED <<mode, timeoutVars, wPC, dueVal, sawArmed, wdSawDue,
                   wdReadDue, dueReached, endSawLate, wCtxCancelled>>

W_EndDue ==
    /\ mode = "watchdog"
    /\ wPC = "armed"
    /\ endSawLate' = (dueVal = "fired")
    /\ dueVal' = "zero"
    /\ wPC' = "ended"
    /\ UNCHANGED <<mode, timeoutVars, wdArmed, sawArmed, wdPC, wdSawDue,
                   wdReadDue, dueReached, wCtxCancelled>>

W_Done ==
    /\ mode = "watchdog"
    /\ wPC = "ended"
    /\ wdPC = "idle"
    /\ ~wdArmed
    /\ UNCHANGED vars

Next ==
    \/ T_ExtStep1
    \/ T_ExtStep2
    \/ T_ExpireRead1
    \/ T_ExpireRead2
    \/ T_ExpireCommit
    \/ T_TimerTrigger
    \/ T_TimerExpire
    \/ T_Req1Return("ok")
    \/ T_Req1Return("err")
    \/ T_Req2Reuse
    \/ T_Done
    \/ W_SetDue1
    \/ W_SetDue2
    \/ W_Tick
    \/ W_WakeStart
    \/ W_WalkInspect
    \/ W_ExpireRead
    \/ W_ExpireCommit
    \/ W_WalkFinish
    \/ W_EndDue
    \/ W_Done

\* --- Invariants ---

\* StopBeforePool: a stale timer callback from request 1 never cancels request 2's context.
NoCrossRequestCancel ==
    ~ctxCancelled[2]

\* KeepLateSuccess: a 2xx/3xx non-stream answer returned after Timeout fired is kept, not turned into 503.
LateSuccessKept ==
    (mode = "timeout" /\ tPC = "req1_done" /\ dlSt = "fired" /\ req1HandlerRes = "ok") =>
        req1Outcome = "ok"

\* ExternalFlagFirst, ExpireReadsDueFirst: the engine watchdog never fires the due of an external Timeout.
WatchdogIgnoresExternal ==
    ~watchdogHitExt

\* ExpireUsesCAS: once handler and watchdog settle, cancellation and EndDue's late flag agree.
CancelAgreesWithLate ==
    (mode = "watchdog" /\ wPC = "ended" /\ wdPC = "idle") =>
        (wCtxCancelled <=> endSawLate)

\* WatchdogStoreBeforeLoad: an active deadline is never left with the watchdog idle and unarmed.
NoStrandedDeadline ==
    (mode = "watchdog" /\ wPC = "armed" /\ dueVal = "due" /\ wdPC = "idle") =>
        wdArmed

=============================================================================
