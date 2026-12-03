---- MODULE CronJobLock ----
\* One Cron job (cron.go) run by several instances of an application against one shared JobLock
\* (joblock.go), ADR 0092. Each instance has a clock of its own (the app's clock, which a host can
\* step forward or back), one timer armed for the next occurrence, and at most one run going.
\* Occurrence k is due at k * Period of the instance's clock, and its claim in the lock is the key
\* "name@due". The instance's clock reading is base + skew: base is what a bitetest.Clock moves
\* (Advance), skew is the host's clock stepped under it (a paused process, a clock set back).
\*
\* The promises, in the words of ADR 0092:
\*   OneInstancePerOccurrence  with a lock, one instance of several runs an occurrence
\*   NeverRepeated             an instance never runs an occurrence twice, a clock set back included
\*   NoOverlap                 runs never overlap: an occurrence due while a run goes is skipped
\*   NoLateRun                 a run starts at its due time or within the grace after it
\*   NoEarlyRun                a clock that went back makes the job wait, not run before its time
\*   NoRunAfterStop            after Stop no run starts
\*   StaleIgnored              a timer that was replaced or stopped changes nothing when it fires late
\* A promise it does not make, and OverlapAcrossInstances.cfg keeps in view: one run at a time across
\* instances (OneRunAtATime). The next occurrence is another key of the lock.
EXTENDS Integers

CONSTANTS
  Instances,    \* the instances of the application, each running the same Cron
  K,            \* occurrences modelled: occurrence k is due at k * Period
  Period,       \* the gap between two occurrences (cronspec "* * * * *": one minute)
  Grace,        \* cronGrace: how late after its due time a run may still start
  Ttl,          \* cronClaimTTL: how long a claim of an occurrence is kept in the lock
  MaxBase,      \* how far each instance's clock is advanced
  MaxGen,       \* bound on the timers an instance arms (a constraint of the configuration)
  Deltas,       \* the steps a host can give an instance's clock: a pause forward, a set back
  MaxJumps,     \* how many such steps each instance takes
  StaleMax,     \* how many late callbacks of a replaced or stopped timer each instance gets
  HasLock,      \* CronOptions.Lock is set; FALSE is the zero value, no lock
  \* Plants: each is TRUE in the code; FALSE brings back the bug it guards.
  ClaimFirst,   \* run claims the occurrence in the lock before it calls fn (cronJob.run, claim)
  GuardBusy,    \* fire skips an occurrence that is due while the last run is still going (busy)
  GuardGrace,   \* fire skips an occurrence whose time passed more than cronGrace ago
  GuardBack,    \* fire waits when the clock reads before the occurrence it was armed for
  GuardGen,     \* fire ignores a timer of an earlier arming (g != c.gen)
  GuardStop     \* fire ignores a timer after the Service stopped (c.stopped, c.ctx.Err)

Occs == 1..K
NoEnd == -99
Max(a, b) == IF a > b THEN a ELSE b
Min(a, b) == IF a < b THEN a ELSE b
Due(k) == k * Period
Phases == {"idle", "claiming", "running"}

VARIABLES
  base,       \* base[i]: what the instance's bitetest.Clock reads, in units from the start
  skew,       \* skew[i]: the host's clock stepped under it; the reading is base + skew
  jumps,      \* jumps[i]: how many steps the host has taken
  due,        \* due[i]: the occurrence the armed timer is for (c.due), 0 when none
  gen,        \* gen[i]: how many timers the job has armed (c.gen)
  live,       \* live[i]: a timer is pending on the clock
  fireAt,     \* fireAt[i]: the base time the pending timer fires at, 0 when none
  phase,      \* phase[i]: "idle", "claiming" (the run asks the lock), "running" (fn is called)
  runOcc,     \* runOcc[i]: the occurrence the run in progress is for
  stopped,    \* stopped[i]: the Service was stopped (its ctx cancelled, its timer stopped)
  inflight,   \* inflight[i]: a callback of the timer was already started when it was stopped
  staleLeft,  \* staleLeft[i]: late callbacks of a replaced timer that may still arrive
  ran,        \* ran[i][k]: how many times instance i called fn for occurrence k
  lockEnd,    \* lockEnd[k]: the end of the claim of occurrence k in the lock, NoEnd when none
  overlap, lateRun, earlyRun, afterStop, staleActed  \* history: what the guards are there to stop

vars == <<base, skew, jumps, due, gen, live, fireAt, phase, runOcc, stopped, inflight, staleLeft,
          ran, lockEnd, overlap, lateRun, earlyRun, afterStop, staleActed>>

Clk(i) == base[i] + skew[i]

\* The first occurrence after d whose time is at or after now (cronSpec.next from max(now - 1ns,
\* due)), 0 when there is none.
NextOcc(d, now) ==
  LET c == {k \in (d + 1)..K : Due(k) >= now}
  IN IF c = {} THEN 0 ELSE CHOOSE k \in c : \A j \in c : k <= j

R(i) == [base |-> base[i], skew |-> skew[i], jumps |-> jumps[i], due |-> due[i], gen |-> gen[i],
         live |-> live[i], fireAt |-> fireAt[i], phase |-> phase[i], runOcc |-> runOcc[i],
         stopped |-> stopped[i], inflight |-> inflight[i], staleLeft |-> staleLeft[i],
         ran |-> ran[i], overlap |-> overlap[i], lateRun |-> lateRun[i], earlyRun |-> earlyRun[i],
         afterStop |-> afterStop[i], staleActed |-> staleActed[i]]

Put(i, r) ==
  /\ base' = [base EXCEPT ![i] = r.base]       /\ skew' = [skew EXCEPT ![i] = r.skew]
  /\ jumps' = [jumps EXCEPT ![i] = r.jumps]    /\ due' = [due EXCEPT ![i] = r.due]
  /\ gen' = [gen EXCEPT ![i] = r.gen]          /\ live' = [live EXCEPT ![i] = r.live]
  /\ fireAt' = [fireAt EXCEPT ![i] = r.fireAt] /\ phase' = [phase EXCEPT ![i] = r.phase]
  /\ runOcc' = [runOcc EXCEPT ![i] = r.runOcc] /\ stopped' = [stopped EXCEPT ![i] = r.stopped]
  /\ inflight' = [inflight EXCEPT ![i] = r.inflight]
  /\ staleLeft' = [staleLeft EXCEPT ![i] = r.staleLeft]
  /\ ran' = [ran EXCEPT ![i] = r.ran]          /\ overlap' = [overlap EXCEPT ![i] = r.overlap]
  /\ lateRun' = [lateRun EXCEPT ![i] = r.lateRun] /\ earlyRun' = [earlyRun EXCEPT ![i] = r.earlyRun]
  /\ afterStop' = [afterStop EXCEPT ![i] = r.afterStop]
  /\ staleActed' = [staleActed EXCEPT ![i] = r.staleActed]

Init ==
  /\ base = [i \in Instances |-> 0] /\ skew = [i \in Instances |-> 0]
  /\ jumps = [i \in Instances |-> 0]
  \* cronJob.begin: the first occurrence after the start, one timer armed for it.
  /\ due = [i \in Instances |-> 1] /\ gen = [i \in Instances |-> 1]
  /\ live = [i \in Instances |-> TRUE] /\ fireAt = [i \in Instances |-> Period]
  /\ phase = [i \in Instances |-> "idle"] /\ runOcc = [i \in Instances |-> 0]
  /\ stopped = [i \in Instances |-> FALSE] /\ inflight = [i \in Instances |-> FALSE]
  /\ staleLeft = [i \in Instances |-> StaleMax]
  /\ ran = [i \in Instances |-> [k \in Occs |-> 0]]
  /\ lockEnd = [k \in Occs |-> NoEnd]
  /\ overlap = [i \in Instances |-> FALSE] /\ lateRun = [i \in Instances |-> FALSE]
  /\ earlyRun = [i \in Instances |-> FALSE] /\ afterStop = [i \in Instances |-> FALSE]
  /\ staleActed = [i \in Instances |-> FALSE]

\* cronJob.fire(g), called by a timer at base time tb, the clock reading now. consumes: the timer
\* that called is the one pending. It returns the instance's record after the call.
Deliver(r, g, consumes, tb, now) ==
  LET stale == g # r.gen \/ r.stopped
      \* fire's first test: c.stopped || g != c.gen || c.ctx.Err() != nil
      ignored == (GuardGen /\ g # r.gen) \/ (GuardStop /\ r.stopped)
      d == r.due
      reallyBusy == r.phase # "idle"
      busy == GuardBusy /\ reallyBusy
      late == now - Due(d)
      run == d # 0 /\ ~busy /\ (~GuardGrace \/ late <= Grace)
      backed == GuardBack /\ now < Due(d)
      nextK == NextOcc(d, now)
      s0 == [r EXCEPT !.staleActed = r.staleActed \/ stale]
      \* the clock went back: armLocked(due, now) again, nothing else
      sBack == [s0 EXCEPT !.gen = s0.gen + 1, !.live = TRUE, !.fireAt = tb + Max(0, Due(d) - now)]
      \* the next occurrence is armed before any run starts, or there is none
      s1 == IF nextK # 0
              THEN [s0 EXCEPT !.gen = s0.gen + 1, !.due = nextK, !.live = TRUE,
                              !.fireAt = tb + Max(0, Due(nextK) - now)]
              ELSE [s0 EXCEPT !.due = 0, !.live = IF consumes THEN FALSE ELSE s0.live,
                              !.fireAt = IF consumes THEN 0 ELSE s0.fireAt]
      direct == ~(HasLock /\ ClaimFirst)    \* fn is called here, with no claim before it
      sRun == [s1 EXCEPT !.overlap = s1.overlap \/ reallyBusy,
                         !.lateRun = s1.lateRun \/ late > Grace,
                         !.earlyRun = s1.earlyRun \/ now < Due(d),
                         !.afterStop = s1.afterStop \/ r.stopped,
                         !.phase = IF reallyBusy THEN s1.phase
                                   ELSE IF direct THEN "running" ELSE "claiming",
                         !.runOcc = IF reallyBusy THEN s1.runOcc ELSE d,
                         !.ran = IF reallyBusy \/ ~direct THEN s1.ran
                                 ELSE [s1.ran EXCEPT ![d] = Min(2, @ + 1)]]
  IN IF ignored THEN r
     ELSE IF backed THEN sBack
     ELSE IF run THEN sRun
     ELSE s1

\* clk.Advance(1): every timer that falls due, earliest first, each with the clock at its time,
\* and timers the calls arm that fall due fire too (internal/clock Fake.Advance).
AdvR(r) ==
  LET target == r.base + 1
      f1 == r.live /\ r.fireAt <= target
      tb1 == Max(r.base, r.fireAt)
      r1 == IF f1 THEN Deliver(r, r.gen, TRUE, tb1, tb1 + r.skew) ELSE r
      f2 == f1 /\ r1.live /\ r1.fireAt <= target
      tb2 == Max(tb1, r1.fireAt)
      r2 == IF f2 THEN Deliver(r1, r1.gen, TRUE, tb2, tb2 + r1.skew) ELSE r1
      f3 == f2 /\ r2.live /\ r2.fireAt <= target
      tb3 == Max(tb2, r2.fireAt)
      r3 == IF f3 THEN Deliver(r2, r2.gen, TRUE, tb3, tb3 + r2.skew) ELSE r2
      f4 == f3 /\ r3.live /\ r3.fireAt <= target
      tb4 == Max(tb3, r3.fireAt)
      r4 == IF f4 THEN Deliver(r3, r3.gen, TRUE, tb4, tb4 + r3.skew) ELSE r3
  IN [r4 EXCEPT !.base = target]

Advance(i) ==
  /\ base[i] < MaxBase
  /\ Put(i, AdvR(R(i)))
  /\ UNCHANGED lockEnd

\* The host steps the instance's clock under the app: a paused process or a clock set forward, a
\* clock set back. Timers do not move; the reading does.
Jump(i) ==
  /\ jumps[i] < MaxJumps
  /\ \E d \in Deltas :
       /\ Clk(i) + d >= 0
       /\ Put(i, [R(i) EXCEPT !.skew = @ + d, !.jumps = @ + 1])
  /\ UNCHANGED lockEnd

\* cronJob.claim: the run asks the lock for the occurrence. MemoryJobLock.Claim answers on the
\* clock of the caller's app: true when the key has no claim or its claim has ended, and the end
\* of the new claim is now + ttl. A ctx that is done claims nothing.
ClaimStep(i) ==
  /\ phase[i] = "claiming"
  /\ LET k == runOcc[i]
         now == Clk(i)
         free == lockEnd[k] = NoEnd \/ now >= lockEnd[k]
     IN IF ~stopped[i] /\ free
          THEN /\ lockEnd' = [lockEnd EXCEPT ![k] = now + Ttl]
               /\ Put(i, [R(i) EXCEPT !.phase = "running",
                                      !.ran = [@ EXCEPT ![k] = Min(2, @ + 1)]])
          ELSE /\ Put(i, [R(i) EXCEPT !.phase = "idle"])
               /\ UNCHANGED lockEnd

\* A store that fails, panics or hangs: the occurrence is skipped, never run without the lock.
ClaimError(i) ==
  /\ phase[i] = "claiming"
  /\ Put(i, [R(i) EXCEPT !.phase = "idle"])
  /\ UNCHANGED lockEnd

\* fn returns (an error or a panic is logged and the schedule goes on): the run ends.
Finish(i) ==
  /\ phase[i] = "running"
  /\ Put(i, [R(i) EXCEPT !.phase = "idle"])
  /\ UNCHANGED lockEnd

\* The app stops: its ctx is cancelled, then cronJob.end sets stopped and stops the timer. A
\* callback already started cannot be recalled.
End(i) ==
  /\ ~stopped[i]
  /\ Put(i, [R(i) EXCEPT !.stopped = TRUE, !.live = FALSE, !.fireAt = 0, !.inflight = live[i]])
  /\ UNCHANGED lockEnd

\* A callback of a timer that was replaced by a later arming arrives (a clock whose Stop does not
\* recall a callback already started).
StaleFire(i) ==
  /\ staleLeft[i] > 0 /\ gen[i] >= 2
  /\ Put(i, [Deliver(R(i), gen[i] - 1, FALSE, base[i], Clk(i)) EXCEPT !.staleLeft = staleLeft[i] - 1])
  /\ UNCHANGED lockEnd

\* The callback that was already started when the Service stopped arrives.
LateFire(i) ==
  /\ inflight[i]
  /\ Put(i, [Deliver(R(i), gen[i], FALSE, base[i], Clk(i)) EXCEPT !.inflight = FALSE])
  /\ UNCHANGED lockEnd

Next == \E i \in Instances :
  Advance(i) \/ Jump(i) \/ ClaimStep(i) \/ ClaimError(i) \/ Finish(i) \/ End(i)
    \/ StaleFire(i) \/ LateFire(i)

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ base \in [Instances -> 0..MaxBase] /\ phase \in [Instances -> Phases]
  /\ due \in [Instances -> 0..K] /\ gen \in [Instances -> 0..(MaxGen + 4)]
  /\ live \in [Instances -> BOOLEAN] /\ stopped \in [Instances -> BOOLEAN]
  /\ ran \in [Instances -> [Occs -> 0..2]]
  /\ \A i \in Instances : live[i] => fireAt[i] > base[i]    \* Advance leaves no timer that is due

OneInstancePerOccurrence ==
  \A k \in Occs : \A i, j \in Instances : i # j => ~(ran[i][k] > 0 /\ ran[j][k] > 0)
NeverRepeated == \A i \in Instances : \A k \in Occs : ran[i][k] <= 1
NoOverlap == \A i \in Instances : ~overlap[i]
\* Not a promise: a claim says who starts an occurrence, not who is still running it (ADR 0092).
OneRunAtATime == \A i, j \in Instances : i # j => ~(phase[i] = "running" /\ phase[j] = "running")
NoLateRun == \A i \in Instances : ~lateRun[i]
NoEarlyRun == \A i \in Instances : ~earlyRun[i]
NoRunAfterStop == \A i \in Instances : ~afterStop[i]
StaleIgnored == \A i \in Instances : ~staleActed[i]

GenBound == \A i \in Instances : gen[i] <= MaxGen
====
