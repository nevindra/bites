---- MODULE JwksFetch ----
\* The lookups of one JWKS key source (jwt/jwks.go, ADR 0062): the lock that lets one fetch run at
\* a time, the MinRefresh wait after an attempt, a lookup that stops waiting when its context ends,
\* the refresh a stale set starts in the background, and what a fetch leaves in the cache.
\*
\* The promises:
\*   OneFetch               no two fetches run at once
\*   CooldownHeld           no fetch begins within MinRefresh of the end of the last one
\*   SetKept                a set once cached is never lost to a failed fetch, a fetch that parses to
\*                          no usable key being one
\*   NoRefusalOfACachedKid  no lookup is answered "unknown" for a kid the cache holds then
\*   OutcomeIsTheEndpoints  a fetch fails only when the endpoint fails, never because the caller left
\*   CancelledLeaves        a waiting lookup whose context ended returns, though the fetch never does
EXTENDS Naturals, FiniteSets

CONSTANTS
  Lookups,  \* model values, each one call of Key
  \* Plants: each is TRUE in the code, and FALSE brings back the bug its guard keeps out.
  SingleFlight,          \* fetching holds one value
  RereadSet,             \* a lookup reads the set again once it holds fetching
  RereadUnderLock,       \* and the last attempt
  Cooldown,              \* no fetch within MinRefresh of the last
  RefreshRechecks,       \* so does a background refresh
  KeepOnFailure,         \* a failed fetch leaves the set
  DetachedFetch,         \* a fetch does not take the caller's cancellation
  WaiterWatchesContext,  \* a waiting lookup selects on its context too
  ReleaseOnlyIfHeld,     \* a lookup that gave up does not release fetching
  NoKeyIsAFailure        \* a document with no usable key is a failed fetch, not an empty set

VARIABLES
  pc,         \* pc[l]: idle, stale, acquire (at the select), locked, fetching or done
  kid,        \* the kid l asks for
  could,      \* could[l]: the canFetch l read before it had fetching
  answer,     \* answer[l]: none, key, unknown, error or gaveup
  bg,         \* bg[l]: the background refresh l started: none, locked or fetching
  lock,       \* what is in the fetching channel
  keys,       \* the kids of the cached set, empty when there is none
  fresh,      \* the set is younger than MaxAge
  cool,       \* the last attempt ended within MinRefresh
  rotated,    \* the endpoint publishes k2 beside k1
  up,         \* the endpoint answers
  hollow,     \* the document it answers with has no usable key
  cancelled,  \* cancelled[l]: l's context ended
  fetches,    \* how many fetches began
  early,      \* history: a fetch began while cool
  lost,       \* history: a cached set was lost
  refused,    \* history: "unknown" for a cached kid
  spurious    \* history: a fetch failed with the endpoint up

vars == <<pc, kid, could, answer, bg, lock, keys, fresh, cool, rotated, up, hollow, cancelled,
          fetches, early, lost, refused, spurious>>

Kids == {"k1", "k2"}
Published == IF rotated THEN Kids ELSE {"k1"}
\* What the endpoint's document holds that this package can use.
Served == IF hollow THEN {} ELSE Published
\* Whether a fetch of it is a success.
Usable == ~hollow \/ ~NoKeyIsAFailure
Fresh == fresh /\ keys # {}
Free == IF SingleFlight THEN lock = {} ELSE TRUE
MayFetch(read) == ~Cooldown \/ read

Init ==
  /\ pc = [l \in Lookups |-> "idle"]
  /\ kid = [l \in Lookups |-> "k1"]
  /\ could = [l \in Lookups |-> FALSE]
  /\ answer = [l \in Lookups |-> "none"]
  /\ bg = [l \in Lookups |-> "none"]
  /\ lock = {}
  /\ keys \in {{}, {"k1"}}  \* no set yet, or one already fetched
  /\ fresh = (keys # {})
  /\ cool = FALSE
  /\ rotated = FALSE
  /\ up = TRUE
  /\ hollow = FALSE
  /\ cancelled = [l \in Lookups |-> FALSE]
  /\ fetches = 0
  /\ early = FALSE
  /\ lost = FALSE
  /\ refused = FALSE
  /\ spurious = FALSE

\* l answers a.
Answer(l, a) ==
  /\ pc' = [pc EXCEPT ![l] = "done"]
  /\ answer' = [answer EXCEPT ![l] = a]

\* Key's first read, under mu: a fresh set with the kid answers at once.
Ask(l) ==
  /\ pc[l] = "idle"
  /\ \E k \in Kids :
       /\ kid' = [kid EXCEPT ![l] = k]
       /\ could' = [could EXCEPT ![l] = ~cool]
       /\ IF k \in keys /\ Fresh THEN Answer(l, "key")
          ELSE /\ pc' = [pc EXCEPT ![l] = IF k \in keys THEN "stale" ELSE "acquire"]
               /\ UNCHANGED answer
  /\ UNCHANGED <<bg, lock, keys, fresh, cool, rotated, up, hollow, cancelled, fetches, early, lost,
                 refused, spurious>>

\* A stale set with the kid: refreshInBackground's try of fetching, then the answer.
Stale(l) ==
  /\ pc[l] = "stale"
  /\ Answer(l, "key")
  /\ IF MayFetch(could[l]) /\ Free
     THEN /\ lock' = lock \cup {<<"bg", l>>}
          /\ bg' = [bg EXCEPT ![l] = "locked"]
     ELSE UNCHANGED <<lock, bg>>
  /\ UNCHANGED <<kid, could, keys, fresh, cool, rotated, up, hollow, cancelled, fetches, early, lost,
                 refused, spurious>>

\* refreshInBackground with fetching: read again, then fetch or release.
Recheck(l) ==
  /\ bg[l] = "locked"
  /\ IF RefreshRechecks /\ (Fresh \/ (Cooldown /\ cool))
     THEN /\ bg' = [bg EXCEPT ![l] = "none"]
          /\ lock' = lock \ {<<"bg", l>>}
          /\ UNCHANGED <<fetches, early>>
     ELSE /\ bg' = [bg EXCEPT ![l] = "fetching"]
          /\ fetches' = fetches + 1
          /\ early' = (early \/ cool)
          /\ UNCHANGED lock
  /\ UNCHANGED <<pc, kid, could, answer, keys, fresh, cool, rotated, up, hollow, cancelled, lost, refused,
                 spurious>>

\* Either select: fetching taken.
Acquire(l) ==
  /\ pc[l] = "acquire" /\ Free
  /\ lock' = lock \cup {<<"l", l>>}
  /\ pc' = [pc EXCEPT ![l] = "locked"]
  /\ UNCHANGED <<kid, could, answer, bg, keys, fresh, cool, rotated, up, hollow, cancelled, fetches,
                 early, lost, refused, spurious>>

\* The second select: the context ended while another lookup or refresh holds fetching.
GiveUp(l) ==
  /\ WaiterWatchesContext
  /\ pc[l] = "acquire" /\ ~Free /\ cancelled[l]
  /\ Answer(l, "gaveup")
  /\ lock' = IF ReleaseOnlyIfHeld THEN lock ELSE {}
  /\ UNCHANGED <<kid, could, bg, keys, fresh, cool, rotated, up, hollow, cancelled, fetches, early, lost,
                 refused, spurious>>

\* With fetching, under mu: read again, then answer from the cache or begin a fetch.
Decide(l) ==
  /\ pc[l] = "locked"
  /\ LET has == RereadSet /\ kid[l] \in keys
         may == MayFetch(IF RereadUnderLock THEN ~cool ELSE could[l])
     IN IF (has /\ Fresh) \/ ~may
        THEN LET a == IF has THEN "key" ELSE IF keys # {} THEN "unknown" ELSE "error"
             IN /\ Answer(l, a)
                /\ lock' = lock \ {<<"l", l>>}
                /\ UNCHANGED <<fetches, early>>
        ELSE /\ pc' = [pc EXCEPT ![l] = "fetching"]
             /\ fetches' = fetches + 1
             /\ early' = (early \/ cool)
             /\ UNCHANGED <<answer, lock>>
  /\ UNCHANGED <<kid, could, bg, keys, fresh, cool, rotated, up, hollow, cancelled, lost, spurious>>

\* What fetchAndStore leaves behind, for a fetch that went well or not.
Store(good) ==
  /\ keys' = IF good THEN Served ELSE IF KeepOnFailure THEN keys ELSE {}
  /\ fresh' = IF good THEN TRUE ELSE fresh
  /\ cool' = TRUE
  /\ lost' = (lost \/ (keys # {} /\ keys' = {}))

\* A lookup's own fetch ends.
Finish(l) ==
  /\ pc[l] = "fetching"
  /\ LET answered == up /\ (DetachedFetch \/ ~cancelled[l])
         good == answered /\ Usable
     IN /\ Store(good)
        /\ LET a == IF good THEN (IF kid[l] \in keys' THEN "key" ELSE "unknown")
                    ELSE (IF kid[l] \in keys THEN "key" ELSE "error")
           IN /\ Answer(l, a)
              /\ refused' = (refused \/ (a = "unknown" /\ kid[l] \in keys'))
        /\ spurious' = (spurious \/ (up /\ ~answered))
  /\ lock' = lock \ {<<"l", l>>}
  /\ UNCHANGED <<kid, could, bg, rotated, up, hollow, cancelled, fetches, early>>

\* A background refresh's fetch ends: its context was never the request's.
FinishRefresh(l) ==
  /\ bg[l] = "fetching"
  /\ Store(up /\ Usable)
  /\ bg' = [bg EXCEPT ![l] = "none"]
  /\ lock' = lock \ {<<"bg", l>>}
  /\ UNCHANGED <<pc, kid, could, answer, rotated, up, hollow, cancelled, fetches, early, refused,
                 spurious>>

\* An answer from the cache, "unknown" included, is checked where it is given.
Refused ==
  \E l \in Lookups : answer'[l] = "unknown" /\ answer[l] # "unknown" /\ kid[l] \in keys'

DecideChecked(l) == Decide(l) /\ refused' = (refused \/ Refused)

\* MaxAge passes, MinRefresh passes, the issuer rotates, the endpoint goes down or comes back, and
\* a request's context ends.
Expire == fresh /\ fresh' = FALSE /\ UNCHANGED <<pc, kid, could, answer, bg, lock, keys, cool,
            rotated, up, hollow, cancelled, fetches, early, lost, refused, spurious>>
Elapse == cool /\ cool' = FALSE /\ UNCHANGED <<pc, kid, could, answer, bg, lock, keys, fresh,
            rotated, up, hollow, cancelled, fetches, early, lost, refused, spurious>>
Rotate == ~rotated /\ rotated' = TRUE /\ UNCHANGED <<pc, kid, could, answer, bg, lock, keys, fresh,
            cool, up, hollow, cancelled, fetches, early, lost, refused, spurious>>
Toggle == up' = ~up /\ UNCHANGED <<pc, kid, could, answer, bg, lock, keys, fresh, cool, rotated,
            hollow, cancelled, fetches, early, lost, refused, spurious>>
Hollow == hollow' = ~hollow /\ UNCHANGED <<pc, kid, could, answer, bg, lock, keys, fresh, cool,
            rotated, up, cancelled, fetches, early, lost, refused, spurious>>
Cancel(l) ==
  /\ pc[l] # "done" /\ ~cancelled[l]
  /\ cancelled' = [cancelled EXCEPT ![l] = TRUE]
  /\ UNCHANGED <<pc, kid, could, answer, bg, lock, keys, fresh, cool, rotated, up, hollow, fetches, early,
                 lost, refused, spurious>>

Step(l) ==
  \/ Ask(l) \/ Stale(l) \/ Recheck(l) \/ Acquire(l) \/ GiveUp(l) \/ DecideChecked(l)
  \/ Finish(l) \/ FinishRefresh(l) \/ Cancel(l)

Next ==
  \/ \E l \in Lookups : Step(l)
  \/ Expire \/ Elapse \/ Rotate \/ Toggle \/ Hollow
  \/ UNCHANGED vars

\* The lookups' own steps are fair. A fetch is not: CancelledLeaves holds though it never ends.
Fairness ==
  \A l \in Lookups : WF_vars(Acquire(l)) /\ WF_vars(GiveUp(l))

Spec == Init /\ [][Next]_vars /\ Fairness

TypeOK ==
  /\ pc \in [Lookups -> {"idle", "stale", "acquire", "locked", "fetching", "done"}]
  /\ kid \in [Lookups -> Kids]
  /\ answer \in [Lookups -> {"none", "key", "unknown", "error", "gaveup"}]
  /\ bg \in [Lookups -> {"none", "locked", "fetching"}]
  /\ keys \subseteq Kids
  /\ fetches \in 0..(2 * Cardinality(Lookups))

OneFetch ==
  Cardinality({l \in Lookups : pc[l] = "fetching"}) + Cardinality({l \in Lookups : bg[l] = "fetching"}) <= 1
CooldownHeld == ~early
SetKept == ~lost
NoRefusalOfACachedKid == ~refused
OutcomeIsTheEndpoints == ~spurious

CancelledLeaves ==
  \A l \in Lookups : (pc[l] = "acquire" /\ cancelled[l]) ~> (pc[l] # "acquire")

====
