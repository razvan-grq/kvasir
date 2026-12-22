--------------------------- MODULE KvasirParallel ---------------------------
(***************************************************************************)
(* Several stimuli in parallel (spec/PROTOCOL-V2.md 0.2.0).                *)
(*                                                                         *)
(* Covers only what stimuli share: the target branch, merge.lock and the   *)
(* worker cap. Each stimulus has one slice. Leases, reviews, crashes,      *)
(* halts and priorities are in KvasirProtocol.tla, which models one        *)
(* stimulus.                                                               *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS
    Stimuli,              \* e.g., {"a", "b", "c"}
    WorkerCap,            \* families.<f>.max_wip
    MaxRounds,            \* deliveries per stimulus before it escalates
    MaxPushes,            \* commits pushed to the target from outside Kvasir
    MutPublishUntested,   \* Mut26: if the target moved, publish the tested merge plus the new commits
    MutDropTargetRecheck, \* Mut27: do not check that the target stayed put during a land
    NULL

VARIABLES
    target,   \* commits on the target branch
    status,   \* queued, ready, claimed, delivered, landed or escalated
    round,    \* deliveries so far, including the current one
    merging,  \* the land that holds merge.lock, or NULL
    tested,   \* every combination of commits that passed the checks
    pushes

vars == <<target, status, round, merging, tested, pushes>>

Delivery(s) == {<<s, r>> : r \in 1..round[s]}
Ended(s) == status[s] \in {"landed", "escalated"}

Init ==
    /\ target = {}
    /\ status = [s \in Stimuli |-> "queued"]
    /\ round = [s \in Stimuli |-> 1]
    /\ merging = NULL
    /\ tested = {{}}
    /\ pushes = 0

Open(s) ==
    /\ status[s] = "queued"
    /\ status' = [status EXCEPT ![s] = "ready"]
    /\ UNCHANGED <<target, round, merging, tested, pushes>>

\* KV-12
Claim(s) ==
    /\ status[s] = "ready"
    /\ Cardinality({u \in Stimuli : status[u] = "claimed"}) < WorkerCap
    /\ status' = [status EXCEPT ![s] = "claimed"]
    /\ UNCHANGED <<target, round, merging, tested, pushes>>

Deliver(s) ==
    /\ status[s] = "claimed"
    /\ status' = [status EXCEPT ![s] = "delivered"]
    /\ UNCHANGED <<target, round, merging, tested, pushes>>

\* KV-19.2: merge onto the current target, whatever landed since the work started
LandBegin(s) ==
    /\ status[s] = "delivered"
    /\ merging = NULL
    /\ merging' = [stm |-> s, from |-> target, commit |-> target \cup Delivery(s)]
    /\ UNCHANGED <<target, status, round, tested, pushes>>

Pass(s) ==
    /\ tested' = tested \cup {merging.commit}
    /\ target' = IF MutPublishUntested THEN merging.commit \cup target ELSE merging.commit
    /\ status' = [status EXCEPT ![s] = "landed"]
    /\ UNCHANGED round

\* A failed check or a conflict sends the slice back for rework. Out of rounds, it escalates.
Fail(s) ==
    /\ IF round[s] < MaxRounds
       THEN /\ status' = [status EXCEPT ![s] = "ready"]
            /\ round' = [round EXCEPT ![s] = @ + 1]
       ELSE /\ status' = [status EXCEPT ![s] = "escalated"]
            /\ UNCHANGED round
    /\ UNCHANGED <<target, tested>>

\* KV-19.3: refused if the target moved during the checks, and the owner tries again
Finish(s) ==
    /\ merging # NULL
    /\ merging.stm = s
    /\ merging' = NULL
    /\ IF target # merging.from /\ ~MutDropTargetRecheck /\ ~MutPublishUntested
       THEN UNCHANGED <<target, status, round, tested>>
       ELSE Pass(s) \/ Fail(s)
    /\ UNCHANGED pushes

\* An outside commit counts as tested. Checking it is not Kvasir's job.
OutsidePush ==
    /\ pushes < MaxPushes
    /\ \E s \in Stimuli : ~Ended(s)
    /\ pushes' = pushes + 1
    /\ target' = target \cup {<<"outside", pushes'>>}
    /\ tested' = tested \cup {target'}
    /\ UNCHANGED <<status, round, merging>>

Next ==
    \/ \E s \in Stimuli : Open(s) \/ Claim(s) \/ Deliver(s) \/ LandBegin(s) \/ Finish(s)
    \/ OutsidePush
    \/ (\A s \in Stimuli : Ended(s)) /\ UNCHANGED vars

\* Strong fairness: waiting for a worker or for merge.lock does not last forever
Fairness ==
    \A s \in Stimuli :
        /\ WF_vars(Open(s)) /\ WF_vars(Deliver(s)) /\ WF_vars(Finish(s))
        /\ SF_vars(Claim(s)) /\ SF_vars(LandBegin(s))

Spec == Init /\ [][Next]_vars /\ Fairness

\* What is on the target passed the checks as one combination, not only stimulus by stimulus
CombinationTested == target \in tested

LandedWorkOnTarget == \A s \in Stimuli : status[s] = "landed" => Delivery(s) \subseteq target

TargetKeepsCommits == [][target \subseteq target']_vars

EveryStimulusEnds == \A s \in Stimuli : <>Ended(s)
=============================================================================
