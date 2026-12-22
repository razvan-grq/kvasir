--------------------------- MODULE KvasirParallel ---------------------------
(***************************************************************************)
(* Several stimuli in parallel (spec/PROTOCOL-V2.md 0.1.3).                *)
(*                                                                         *)
(* Covers only what stimuli share: the target branch, merge.lock and the   *)
(* worker cap. Each stimulus has one slice at a time. Leases, reviews,     *)
(* crashes, halts and priorities are in KvasirProtocol.tla, which models   *)
(* one stimulus.                                                           *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS
    Stimuli,              \* e.g., {"a", "b", "c"}
    WorkerCap,            \* families.<f>.max_wip
    MaxRounds,            \* deliveries per stimulus before it escalates
    MaxPushes,            \* commits pushed to the target from outside Kvasir
    LandFirst,            \* BOOLEAN: no settle starts while another stimulus can land
    MutLandSkipsRetest,   \* Mut26: land without a retest although the target has moved
    MutDropTargetRecheck, \* Mut27: do not check that the target stayed put during a land
    MutSettleOldBase,     \* Mut28: settle on the commit the stimulus opened from
    NULL

VARIABLES
    target,   \* commits on the target branch
    status,   \* queued, ready, claimed, delivered, settled (can land), landed or escalated
    round,    \* deliveries so far, including the current one
    head,     \* integration branch, {} until a slice has settled
    merging,  \* the settle or land that holds merge.lock, or NULL
    tested,   \* every combination of commits that passed the checks
    pushes,
    retests   \* landings that had to run the checks again

vars == <<target, status, round, head, merging, tested, pushes, retests>>

Delivery(s) == {<<s, r>> : r \in 1..round[s]}
Ended(s) == status[s] \in {"landed", "escalated"}

Init ==
    /\ target = {}
    /\ status = [s \in Stimuli |-> "queued"]
    /\ round = [s \in Stimuli |-> 1]
    /\ head = [s \in Stimuli |-> {}]
    /\ merging = NULL
    /\ tested = {{}}
    /\ pushes = 0
    /\ retests = 0

Open(s) ==
    /\ status[s] = "queued"
    /\ status' = [status EXCEPT ![s] = "ready"]
    /\ UNCHANGED <<target, round, head, merging, tested, pushes, retests>>

\* KV-12
Claim(s) ==
    /\ status[s] = "ready"
    /\ Cardinality({u \in Stimuli : status[u] = "claimed"}) < WorkerCap
    /\ status' = [status EXCEPT ![s] = "claimed"]
    /\ UNCHANGED <<target, round, head, merging, tested, pushes, retests>>

Deliver(s) ==
    /\ status[s] = "claimed"
    /\ status' = [status EXCEPT ![s] = "delivered"]
    /\ UNCHANGED <<target, round, head, merging, tested, pushes, retests>>

\* KV-19.1: the first slice settles on the current target, a later one on the integration head
SettleBegin(s) ==
    LET base == IF head[s] # {} THEN head[s] ELSE IF MutSettleOldBase THEN {} ELSE target IN
    /\ status[s] = "delivered"
    /\ merging = NULL
    /\ LandFirst => \A u \in Stimuli : status[u] # "settled"
    /\ merging' = [op |-> "settle", stm |-> s, from |-> target, commit |-> base \cup Delivery(s), retest |-> TRUE]
    /\ UNCHANGED <<target, status, round, head, tested, pushes, retests>>

\* KV-19.2: no retest when the integration head already contains the target
LandBegin(s) ==
    LET retest == ~(target \subseteq head[s]) /\ ~MutLandSkipsRetest IN
    /\ status[s] = "settled"
    /\ merging = NULL
    /\ merging' = [op |-> "land", stm |-> s, from |-> target, commit |-> head[s] \cup target, retest |-> retest]
    /\ retests' = IF retest THEN retests + 1 ELSE retests
    /\ UNCHANGED <<target, status, round, head, tested, pushes>>

Pass(s) ==
    /\ tested' = IF merging.retest THEN tested \cup {merging.commit} ELSE tested
    /\ round' = round
    /\ IF merging.op = "settle"
       THEN /\ status' = [status EXCEPT ![s] = "settled"]
            /\ head' = [head EXCEPT ![s] = merging.commit]
            /\ target' = target
       ELSE /\ status' = [status EXCEPT ![s] = "landed"]
            /\ head' = head
            /\ target' = merging.commit

\* After a failed land, the correction starts from the failed merge. Out of rounds, or a conflict on land, escalates.
Fail(s, conflict) ==
    LET over == round[s] >= MaxRounds \/ (conflict /\ merging.op = "land") IN
    /\ merging.retest
    /\ status' = [status EXCEPT ![s] = IF over THEN "escalated" ELSE "ready"]
    /\ round' = IF over THEN round ELSE [round EXCEPT ![s] = @ + 1]
    /\ head' = IF merging.op = "land" /\ ~over THEN [head EXCEPT ![s] = merging.commit] ELSE head
    /\ UNCHANGED <<target, tested>>

\* The checks have finished. A land is refused if the target moved meanwhile, and the owner tries again.
Finish(s) ==
    /\ merging # NULL
    /\ merging.stm = s
    /\ merging' = NULL
    /\ IF merging.op = "land" /\ target # merging.from /\ ~MutDropTargetRecheck
       THEN UNCHANGED <<target, status, round, head, tested>>
       ELSE Pass(s) \/ \E conflict \in BOOLEAN : Fail(s, conflict)
    /\ UNCHANGED <<pushes, retests>>

\* An outside commit counts as tested. Checking it is not Kvasir's job.
OutsidePush ==
    /\ pushes < MaxPushes
    /\ \E s \in Stimuli : ~Ended(s)
    /\ pushes' = pushes + 1
    /\ target' = target \cup {<<"outside", pushes'>>}
    /\ tested' = tested \cup {target'}
    /\ UNCHANGED <<status, round, head, merging, retests>>

Next ==
    \/ \E s \in Stimuli : Open(s) \/ Claim(s) \/ Deliver(s) \/ SettleBegin(s) \/ LandBegin(s) \/ Finish(s)
    \/ OutsidePush
    \/ (\A s \in Stimuli : Ended(s)) /\ UNCHANGED vars

\* Strong fairness: waiting for a worker or for merge.lock does not last forever
Fairness ==
    \A s \in Stimuli :
        /\ WF_vars(Open(s)) /\ WF_vars(Deliver(s)) /\ WF_vars(Finish(s))
        /\ SF_vars(Claim(s)) /\ SF_vars(SettleBegin(s)) /\ SF_vars(LandBegin(s))

Spec == Init /\ [][Next]_vars /\ Fairness

\* What is on the target passed the checks as one combination, not only stimulus by stimulus
CombinationTested == target \in tested

LandedWorkOnTarget == \A s \in Stimuli : status[s] = "landed" => Delivery(s) \subseteq target

TargetKeepsCommits == [][target \subseteq target']_vars

\* Holds only with LandFirst and no outside pushes
NoRetest == retests = 0

EveryStimulusEnds == \A s \in Stimuli : <>Ended(s)
=============================================================================
