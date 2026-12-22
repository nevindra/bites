---- MODULE Idempotency ----
\* One Idempotency-Key, in one scope on one route, met by concurrent requests (ADR 0090). The key
\* maps to an entry of the in-memory store: a claim while a request runs, an answer once one has
\* finished, nothing otherwise. middleware.Serve claims the key before the handler with a token of
\* its own, runs the handler, then keeps the answer (Complete) when the request did its work or
\* releases its claim by that token (Release, in a deferred call that a panic goes through) when it
\* did not. A request that finds the key held is a duplicate and gets the answer
\* middleware.duplicate gives. Time is abstract: an entry's expiry has either not passed or
\* passed. Two keys, two routes or two scopes are two entries that never meet, so one key is the
\* whole rule.
\*
\* A shared store can fail at two places (ClaimFails, CompleteFails): its Claim may return an
\* error after it has taken the claim (a commit whose acknowledgement was lost), and Serve releases
\* that claim by its token; and it may keep neither the answer of a request that did its work nor
\* that it was handled, and Serve then leaves the claim, so a retry is a 409 and not a second run.
\*
\* A shared store's client may send a Claim again when the reply of the first is lost (ClaimsResend:
\* go-redis does), so the first run takes the claim and the request hears the answer of the second,
\* any number of steps of the others later. The store answers it Claimed, since the token is its own.
\*
\* The promises, in the words of ADR 0090:
\*   HandlerRunsOnce      while an answer lives the handler's work is done once: no second run
\*                        starts beside a run or after one that did its work
\*   NoRunBesideARun      no two requests run the handler at once
\*   NoRunBesideALiveClaim while a claim lives no other request runs the handler, except one
\*                        whose own claim passed its InFlight (a handler longer than InFlight)
\*   NoRunAfterKeptWork   no request runs the handler after one did its work, in one life of
\*                        the key, unless the store dropped the answer to make room
\*   NoForeignAnswer      a duplicate never gets another request's answer: the key sent with
\*                        another fingerprint is refused, not answered
\*   ReplayIsKeptWork     a replay is the answer of a request that did its work
\*   NoClaimLeftBehind    a claim is never left once its request has ended (a failure, a panic
\*                        and a Claim that returned an error included), so a retry is not a 409
\*                        until InFlight passes; the one claim left on purpose is that of a
\*                        request whose work the store kept nothing of
\*   AnswerKept           the answer of a request that did its work is kept until its time to
\*                        live, or, when the store kept nothing of it, its claim holds the key
EXTENDS Naturals, FiniteSets

CONSTANTS
  Requests,     \* the requests that carry the key, each one HTTP request
  Other,        \* the requests whose fingerprint differs from the others' (body, path or query)
  ClaimsLapse,  \* a handler may outlive InFlight, so a claim can pass its time while it runs
  Evicts,       \* the store may drop the key's answer to make room for another key
  ClaimFails,   \* the store's Claim may take the claim and then return an error
  CompleteFails, \* the store may keep neither an answer nor that its request was handled
  ClaimsResend,  \* the store's client sends a Claim again when the reply of the first is lost
  \* Plants: each is TRUE in the code; FALSE brings back the bug it guards.
  CompareFingerprint,   \* duplicate answers 422 when the fingerprint is not the entry's
  ClaimAtomic,          \* Claim reads and writes the key under one lock (memory.Claim)
  ReleaseOnEnd,         \* a request that did not do its work releases its claim, a panic too
  ReleaseKeepsAnswers,  \* Release removes a claim and nothing else (memory.Release)
  ReleaseChecksToken,   \* Release removes the claim only when it holds the caller's token (memory.Release)
  CompleteKeeps,        \* a request that did its work keeps its answer with Complete
  CompleteAlways,       \* Complete keeps the answer whether or not the key still holds a claim
  EvictSparesClaims,    \* making room drops answers, never a claim that has not passed its time
  ReleaseOnClaimError,  \* a Claim that returned an error is followed by a Release of its token
  HoldUnkept,           \* the claim of a request whose answer the store did not keep is left
  ClaimKnowsToken       \* a Claim that finds its own token held answers Claimed (claimScript)

None == 0
Fp(r) == IF r \in Other THEN "b" ELSE "a"
Outcomes == {"ok", "large", "fail"}   \* fail: an error answer, a 4xx or a 5xx, a panic, a timeout

VARIABLES
  entry,    \* the key's entry in the store: "none", "claim" or "done"
  owner,    \* the request whose claim or answer the entry holds, or None
  big,      \* the entry's answer is the marker that it was too large to keep (IdempotencyAnswer.TooLarge)
  expired,  \* the entry's time has passed: a claim past its inFlight, an answer past its ttl
  life,     \* how many answers have run out their ttl (a history variable): a new key after each
  pc,       \* pc[r]: "new", "looked", "resent" (its claim is taken, the reply lost), "running",
            \* "ended"
  res,      \* res[r]: what request r was answered: "none", "ran", "replay", "running", "large",
            \* "mismatch", or "error" when the store's Claim failed
  out,      \* out[r]: how the handler of r ended: "none", "ok", "large", "fail"
  from,     \* from[r]: the request whose entry the duplicate r met, or None
  gen,      \* gen[r]: the life of the key when r claimed it (a history variable)
  lapsed,   \* the requests whose claim passed its time while they ran (a history variable)
  rerun,    \* a request claimed the key after one of the same life did its work (a history variable)
  unkept    \* the requests whose work the store kept nothing of (a history variable)

vars == <<entry, owner, big, expired, life, pc, res, out, from, gen, lapsed, rerun, unkept>>

Init ==
  /\ entry = "none" /\ owner = None /\ big = FALSE /\ expired = FALSE /\ life = 1
  /\ pc = [r \in Requests |-> "new"] /\ res = [r \in Requests |-> "none"]
  /\ out = [r \in Requests |-> "none"] /\ from = [r \in Requests |-> None]
  /\ gen = [r \in Requests |-> 0]
  /\ lapsed = {} /\ rerun = FALSE /\ unkept = {}

\* A key with no entry, or whose entry has passed its time, is free: Claim forgets the old entry.
Free == entry = "none" \/ expired

\* r is told Claimed: its handler runs.
Run(r) ==
  /\ pc' = [pc EXCEPT ![r] = "running"] /\ gen' = [gen EXCEPT ![r] = life]
  /\ rerun' = (rerun \/ \E w \in Requests : gen[w] = life /\ out[w] \in {"ok", "large"})
  /\ UNCHANGED <<life, res, out, from, lapsed, unkept>>

\* memory.Claim on a free key: the claim is recorded with r's token, held until now+InFlight.
Take(r) ==
  /\ entry' = "claim" /\ owner' = r /\ big' = FALSE /\ expired' = FALSE
  /\ Run(r)

\* middleware.duplicate: the key is held. A fingerprint that is not the entry's is a 422, then a
\* claim still running is a 409, then an answer too large to keep is a 409, then the replay.
Duplicate(r) ==
  /\ res' = [res EXCEPT ![r] =
       IF CompareFingerprint /\ Fp(owner) # Fp(r) THEN "mismatch"
       ELSE IF entry = "claim" THEN "running"
       ELSE IF big THEN "large"
       ELSE "replay"]
  /\ from' = [from EXCEPT ![r] = owner]
  /\ pc' = [pc EXCEPT ![r] = "ended"]
  /\ UNCHANGED <<entry, owner, big, expired, life, out, gen, lapsed, rerun, unkept>>

\* middleware.Serve up to the store's Claim, which is one step: the lookup and the write are
\* under one lock.
Claim(r) ==
  /\ ClaimAtomic /\ pc[r] = "new"
  /\ IF Free THEN Take(r) ELSE Duplicate(r)

\* The first run of a Claim of a free key whose reply is lost: the claim is taken and the request
\* has heard nothing. (A first run that finds the key held answers as the second does.)
ClaimLost(r) ==
  /\ ClaimsResend /\ pc[r] = "new" /\ Free
  /\ entry' = "claim" /\ owner' = r /\ big' = FALSE /\ expired' = FALSE
  /\ pc' = [pc EXCEPT ![r] = "resent"]
  /\ UNCHANGED <<life, res, out, from, gen, lapsed, rerun, unkept>>

\* The same Claim run again, with the same token.
ClaimAgain(r) ==
  /\ pc[r] = "resent"
  /\ IF Free THEN Take(r)
     ELSE IF ClaimKnowsToken /\ entry = "claim" /\ owner = r
            THEN Run(r) /\ UNCHANGED <<entry, owner, big, expired>>
            ELSE Duplicate(r)

\* Without the lock (ClaimAtomic FALSE) the lookup and the write are two steps, and a request that
\* found the key free writes its claim over whatever has been written since.
Look(r) ==
  /\ ~ClaimAtomic /\ pc[r] = "new"
  /\ IF Free
       THEN /\ pc' = [pc EXCEPT ![r] = "looked"]
            /\ UNCHANGED <<entry, owner, big, expired, life, res, out, from, gen, lapsed, rerun,
                           unkept>>
       ELSE Duplicate(r)

Write(r) ==
  /\ pc[r] = "looked"
  /\ Take(r)

\* memory.Release by r: it removes the claim that holds r's token, past its time or not, and
\* nothing else. With ReleaseChecksToken FALSE it removes a claim whoever's (the Release(key) of
\* before the token), and with ReleaseKeepsAnswers FALSE an answer too.
Released(r) ==
  \/ entry = "claim" /\ (owner = r \/ ~ReleaseChecksToken)
  \/ entry = "done" /\ ~ReleaseKeepsAnswers

Forget ==
  /\ entry' = "none" /\ owner' = None /\ big' = FALSE /\ expired' = FALSE

\* The handler returned (or panicked) and serve settles the claim. A request that did its work
\* (ok, or an answer too large to keep) calls Complete, which replaces whatever the key holds
\* with its answer and a new time to live; with CompleteAlways FALSE only a key that still holds
\* a claim takes it. A request that did not do its work leaves the claim to the deferred Release.
Finish(r, o) ==
  /\ pc[r] = "running" /\ o \in Outcomes
  /\ pc' = [pc EXCEPT ![r] = "ended"] /\ res' = [res EXCEPT ![r] = "ran"]
  /\ out' = [out EXCEPT ![r] = o]
  /\ IF o = "fail" \/ ~CompleteKeeps
       THEN IF ReleaseOnEnd /\ Released(r) THEN Forget ELSE UNCHANGED <<entry, owner, big, expired>>
       ELSE IF CompleteAlways \/ entry = "claim"
              THEN /\ entry' = "done" /\ owner' = r /\ big' = (o = "large") /\ expired' = FALSE
              ELSE UNCHANGED <<entry, owner, big, expired>>
  /\ UNCHANGED <<life, from, gen, lapsed, rerun, unkept>>

\* The store's Claim takes the claim of a free key and then returns an error, so no handler runs
\* and the request is a 500. Serve releases by r's token, which removes that claim and nothing
\* else; with ReleaseOnClaimError FALSE the claim is left, held by no request.
ClaimError(r) ==
  /\ ClaimFails /\ pc[r] = "new"
  /\ pc' = [pc EXCEPT ![r] = "ended"] /\ res' = [res EXCEPT ![r] = "error"]
  /\ IF ReleaseOnClaimError
       THEN IF Free \/ Released(r) THEN Forget ELSE UNCHANGED <<entry, owner, big, expired>>
       ELSE IF Free
              THEN entry' = "claim" /\ owner' = r /\ big' = FALSE /\ expired' = FALSE
              ELSE UNCHANGED <<entry, owner, big, expired>>
  /\ UNCHANGED <<life, out, from, gen, lapsed, rerun, unkept>>

\* The handler did its work and every Complete failed, the marker's too: the claim is left to its
\* InFlight. With HoldUnkept FALSE it is released, as for a request that did no work.
FinishUnkept(r, o) ==
  /\ CompleteFails /\ pc[r] = "running" /\ o \in {"ok", "large"}
  /\ pc' = [pc EXCEPT ![r] = "ended"] /\ res' = [res EXCEPT ![r] = "ran"]
  /\ out' = [out EXCEPT ![r] = o] /\ unkept' = unkept \cup {r}
  /\ IF ~HoldUnkept /\ Released(r) THEN Forget ELSE UNCHANGED <<entry, owner, big, expired>>
  /\ UNCHANGED <<life, from, gen, lapsed, rerun>>

\* Time passes: an answer outlives its TTL, and with ClaimsLapse a claim its InFlight, whether or
\* not the request that holds it is still running. A claim that passes its time while its request
\* runs makes that request lapsed. An answer that passes its time makes every request still running
\* lapsed too: each claimed the key before that answer was kept (the key was not free since), and
\* the answer's TTL is at least InFlight (New refuses an InFlight over the TTL), so each one's
\* claim had passed its time already.
Expire ==
  /\ entry # "none" /\ ~expired
  /\ entry = "done" \/ ClaimsLapse
  /\ expired' = TRUE
  /\ life' = IF entry = "done" THEN life + 1 ELSE life
  /\ lapsed' = lapsed \cup ({r \in Requests : pc[r] = "running"} \cap (IF entry = "done" THEN Requests ELSE {owner}))
  /\ UNCHANGED <<entry, owner, big, pc, res, out, from, gen, rerun, unkept>>

\* memory.makeRoom: another key needs room, so the oldest answer is dropped before its
\* time. A claim is not dropped, unless it has passed its time, which no request holds any more
\* (and which Claim treats as free already); with EvictSparesClaims FALSE a live claim is dropped
\* too, as an LRU would.
Evict ==
  /\ Evicts
  /\ entry = "done" \/ (~EvictSparesClaims /\ entry = "claim" /\ ~expired)
  /\ Forget
  /\ UNCHANGED <<life, pc, res, out, from, gen, lapsed, rerun, unkept>>

Next ==
  \/ \E r \in Requests : Claim(r) \/ Look(r) \/ Write(r) \/ ClaimError(r)
       \/ ClaimLost(r) \/ ClaimAgain(r)
       \/ \E o \in Outcomes : Finish(r, o) \/ FinishUnkept(r, o)
  \/ Expire
  \/ Evict

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ entry \in {"none", "claim", "done"}
  /\ owner \in {None} \cup Requests
  /\ big \in BOOLEAN /\ expired \in BOOLEAN /\ life \in Nat
  /\ pc \in [Requests -> {"new", "looked", "resent", "running", "ended"}]
  /\ res \in [Requests -> {"none", "ran", "replay", "running", "large", "mismatch", "error"}]
  /\ out \in [Requests -> {"none", "ok", "large", "fail"}]
  /\ from \in [Requests -> {None} \cup Requests]
  /\ gen \in [Requests -> Nat]
  /\ lapsed \subseteq Requests /\ rerun \in BOOLEAN /\ unkept \subseteq Requests

\* The requests whose handler work counts in the current life of the key: running, or done and
\* not a failure. A failure did nothing, so its claim is released and a retry may run.
Works == {r \in Requests : gen[r] = life /\ (pc[r] = "running" \/ out[r] \in {"ok", "large"})}
Runners == {r \in Requests : pc[r] = "running"}

HandlerRunsOnce == Cardinality(Works) <= 1

NoRunBesideARun == Cardinality(Runners) <= 1

NoRunBesideALiveClaim == (entry = "claim" /\ ~expired) => Runners \ {owner} \subseteq lapsed

NoRunAfterKeptWork == ~rerun

NoForeignAnswer ==
  \A r \in Requests : res[r] \in {"replay", "running", "large"} => Fp(from[r]) = Fp(r)

ReplayIsKeptWork ==
  \A r \in Requests :
    /\ res[r] = "replay" => out[from[r]] = "ok"
    /\ res[r] = "large" => out[from[r]] = "large"

NoClaimLeftBehind ==
  (entry = "claim" /\ ~expired) => (pc[owner] \in {"running", "resent"} \/ owner \in unkept)

AnswerKept ==
  (\E r \in Requests : gen[r] = life /\ out[r] \in {"ok", "large"})
    => (entry = "done" \/ (entry = "claim" /\ owner \in unkept))
====
