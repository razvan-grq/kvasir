--------------------------- MODULE KvasirProtocol ---------------------------
(***************************************************************************)
(* Formal TLA+ specification of the Kvasir v0.1 coordination bus kernel    *)
(* (spec/PROTOCOL-V2.md 0.1.3, KV-01..KV-25).                              *)
(*                                                                         *)
(* Models:                                                                 *)
(*  - Stimulus lifecycle: open, delegate, two-phase settle & land          *)
(*    (merge.lock -> bus.lock guard verification, snapshots & commit       *)
(*    re-checks per KV-03 & KV-19 0.1.2, including E_0, B_0, H_0, I, T),   *)
(*    pending_head crash/recovery kill points on settle, green land & red  *)
(*    land, and full spec escalate (owner/human/holder)                    *)
(*  - Shared capability pool (N=2 and N=3 capabilities), WIP bulkheads,    *)
(*    tried_families rotation with wrap-around (KV-12, KV-15, SR-07)       *)
(*  - Monotonic claim_epoch fencing across all five KV-13 holder verbs     *)
(*    (deliver, renew, release, fail, holder escalate), renewals bounded   *)
(*    by MaxRenewals / L_max, rework lease-field clearing (L14), and       *)
(*    explicit expire under WF(Expire)                                     *)
(*  - Cross-family review gate: verify & tiebreak (claimed -> settled on   *)
(*    deliver; settled tiebreak decides per KV-18), reproduced-over-read   *)
(*    override, optional reviews when ~requires_verify, and stale-round    *)
(*    guard (KV-18)                                                        *)
(*  - Operating modes (cruise, strict, incident halt/resume) & metastable  *)
(*    drain window (KV-07, KV-08, KV-16)                                   *)
(*  - 21 single-guard boolean mutation toggles across 25 controls          *)
(***************************************************************************)

EXTENDS Naturals, Sequences, FiniteSets, TLC

CONSTANTS
    Families,                   \* e.g., {"f1", "f2", "f3"}
    Scopes,                     \* e.g., {"s1", "s2"}
    MaxSlices,                  \* limits.max_slices_per_stimulus (e.g., 1 or 2)
    MaxWIPPerStimulus,          \* limits.max_wip_per_stimulus
    FamilyMaxWIP,               \* families.<f>.max_wip
    MaxRounds,                  \* limits.hard_max_rounds (e.g., 2)
    MaxReoffers,                \* limits.max_reoffers (e.g., 1)
    MaxRenewals,                \* limits.max_renewals / L_max proxy (e.g., 1)
    AllowHalt,                  \* BOOLEAN: enable halt / resume transitions
    AllowDrain,                 \* BOOLEAN: enable metastable drain window
    AllowTargetDrift,           \* BOOLEAN: enable external commit on target_branch
    AllowCrashes,               \* BOOLEAN: enable mid-commit pending_head crash
    AllowReviews,               \* BOOLEAN: enable cross-family verify / tiebreak gate
    AllowEmptyDeliver,          \* BOOLEAN: enable KV-17 empty delivery (delivered_commit == base_commit)
    CapFaultsForLiveness,       \* BOOLEAN: FALSE in safety (unbounded faults); TRUE in liveness
    \* --- Mandatory failing-mutation toggles (all FALSE in baseline) ---
    MutDropDeliverEpochCheck,   \* M01 (TODO #1 / KV-13): drop claim_epoch fence on holder verbs
    MutDropClaimEpochIncrement, \* M02 (TODO #2 / KV-13): keep claim_epoch at 1 across re-claims
    MutDisableExpire,           \* M03 (TODO #3 / KV-14): disable expire transition
    MutUnboundedRenew,          \* M04 (TODO #4 / KV-14): ignore MaxRenewals cap on renew
    MutBanTriedFamilies,        \* M05 (SR-07 / KV-15): never wrap tried_families
    MutReleaseNoReofferCount,   \* M06 (SR-07 / KV-23): release leaves reoffer_count unchanged
    MutChildBudgetOnReview,     \* M07 (SR-09 / KV-23): do not decrement parent child_budget on tiebreak
    MutAllowStaleRoundReview,   \* M08 (SM-2 / KV-18): allow rework during active review & skip round/base check
    MutDropFailedSettleGuard,   \* M09 (SM-1 / SR-23): ignore failed_settle_head guard on settle
    MutDropEscalationCascade,   \* M10 (SM-3 / KV-20): leave non-terminal peers active on escalate
    MutTwoRefGreenLand,         \* M11 (B-4 / KV-03): advance int_head before target_head crash on green land
    MutDropCommitRecheck,       \* M12, Mut24 (SR-05 / KV-19): skip bus.lock guard & CAS re-check on SettleCommit/LandCommit
    MutDropFailedLandGuard,     \* M13 (SR-10 / TR-17): ignore int_head # failed_land_commit guard on land
    MutUnboundedSlices,         \* M14 (SM-6 / KV-23): allow delegate past MaxSlices budget
    MutDropSettleEpochRecheck,  \* M15 (TR-03, TR-24 / KV-19.1): skip h.claim_epoch == E_0 re-check on SettleCommit
    MutDropSettleBudgetRecheck, \* M16 (TR-04, TR-16, TR-24 / KV-19.1): skip h.child_budget == B_0 re-check on SettleCommit
    MutPreLockLandVerify,       \* M17 (TR-22 / KV-19.2): check land §4.2 guards before merge.lock without re-verifying on acquire
    MutDropEscalateFairness,    \* M18 (TR-26 / KV-24): drop stuck-only owner/human escalate fairness in SpecLiteral
    MutKeepStaleBase,           \* Mut21, Mut23: keep the old base on failed-settle rework and on settle
    MutKeepDeadlines,           \* Mut22: rebase time but keep absolute deadlines
    NULL                        \* TLC model value

\* Mut25: land without a retest although the target has moved. The control overrides this
\* definition, so the other configurations do not list it.
MutLandSkipsRetest == FALSE

\* Fixed handoff identifier universe (extended by 1 slot only under MutUnboundedSlices)
ImplSlots == IF MutUnboundedSlices THEN MaxSlices + 1 ELSE MaxSlices
ImplIds == {<<"I", s>> : s \in 1..ImplSlots}
VerifyIds == {<<"V", s, r>> : s \in 1..ImplSlots, r \in 1..MaxRounds}
TiebreakIds == {<<"T", s, r>> : s \in 1..ImplSlots, r \in 1..MaxRounds}
AllIds == ImplIds \cup VerifyIds \cup TiebreakIds

\* Subset of AllIds that can ever leave "unused" under the active constants
ReachableIds ==
    ImplIds
    \cup (IF AllowReviews THEN VerifyIds ELSE {})
    \cup (IF AllowReviews /\ Cardinality(Families) >= 3 THEN TiebreakIds ELSE {})

HandoffKindOf(id) ==
    IF id[1] = "I" THEN "implement"
    ELSE IF id[1] = "V" THEN "verify"
    ELSE "tiebreak"

StageNum(kind) ==
    IF kind = "implement" THEN 0
    ELSE IF kind = "verify" THEN 1
    ELSE 2

PhaseNum(st) ==
    IF st = "ready" THEN 2
    ELSE IF st = "claimed" THEN 1
    ELSE 0 \* "delivered"

\* Path-order-independent deterministic commit identifier for (handoff_id, round, epoch)
CommitAtom(id, r, e) ==
    IF id[1] = "I" THEN 1000 * id[2] + 100 * r + e
    ELSE IF id[1] = "V" THEN 10000 + 1000 * id[2] + 100 * r + e
    ELSE 20000 + 1000 * id[2] + 100 * r + e

\* Two capabilities on 1-slice 3-family suites ("cap2" + "cap3"); full pool on multi-slice
CapSet ==
    IF Cardinality(Families) >= 3 THEN
        IF MaxSlices = 1 THEN {"cap2", "cap3"} ELSE {"cap3"}
    ELSE {"cap2"}

RankedSet(cap) ==
    IF cap = "cap2" THEN
        IF Cardinality(Families) <= 2 THEN Families
        ELSE CHOOSE S \in SUBSET Families : Cardinality(S) = 2
    ELSE Families

NonEmptyScopes == (SUBSET Scopes) \ {{}}

VARIABLES
    bus_mode,           \* "cruise" | "strict" | "incident"
    draining,           \* BOOLEAN: bus_now_ns < bus.drain_until_ns
    target_head,        \* Set of integer commit atoms on refs/heads/<bus.target_branch>
    ext_drifted,        \* BOOLEAN: bounds external target_branch move to 1
    halt_used,          \* BOOLEAN: bounds halt episodes when CapFaultsForLiveness = TRUE
    drain_used,         \* BOOLEAN: bounds drain episodes when CapFaultsForLiveness = TRUE
    crash_used,         \* BOOLEAN: bounds SIGKILL episodes when CapFaultsForLiveness = TRUE
    stm_status,         \* "unopened" | "active" | "settled" | "escalated"
    slice_count,        \* 0..ImplSlots (KV-11, SR-29)
    int_head,           \* Set of integer commit atoms on refs/heads/kvasir/<stm>/integration
    tested_commit,      \* Set of integer commit atoms or NULL
    failed_land_commit, \* Set of integer commit atoms or NULL (SR-10)
    pending_head,       \* NULL or [op, commit, hid, ref_written]
    in_flight_merge,    \* NULL or [op, hid, snap_head, snap_target, snap_epoch, snap_budget, fast_path, merged]
    h,                  \* Function [AllIds -> HandoffRecord]
    last_op,            \* Diagnostic tag classifying bus_step vs env_* for KV-23
    land_waiting        \* BOOLEAN (Mut19 / TR-22 only): pre-verified land call waiting to acquire merge.lock

vars == <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
          stm_status, slice_count, int_head, tested_commit,
          failed_land_commit, pending_head, in_flight_merge, h, last_op, land_waiting>>

-----------------------------------------------------------------------------
(* Helper Predicates & Functions                                           *)
-----------------------------------------------------------------------------

BlankHandoff(id) == [
    status             |-> "unused",
    kind               |-> HandoffKindOf(id),
    parent_id          |-> IF id[1] = "I" THEN NULL ELSE <<"I", id[2]>>,
    cap                |-> "cap2",
    exclude_families   |-> {},
    tried_families     |-> {},
    base_commit        |-> {},
    failed_settle_head |-> NULL,
    write_scope        |-> {},
    round              |-> 1,
    child_budget       |-> IF id[1] = "I" THEN 2 ELSE 0,
    reoffer_count      |-> 0,
    claim_epoch        |-> 0,
    claimed_by         |-> NULL,
    lease_fresh        |-> FALSE,
    holder_fault       |-> "none",
    renew_count        |-> 0,
    requires_verify    |-> FALSE,
    verdict            |-> NULL,
    fidelity           |-> "none",
    delivered_commit   |-> NULL,
    zombies            |-> {},
    zombie_mutated     |-> FALSE
]

ActiveStatuses == {"ready", "claimed", "delivered"}
TerminalStatuses == {"settled", "escalated", "dlq"}

FamilyClaimedCount(f) ==
    Cardinality({id \in AllIds : h[id].status = "claimed" /\ h[id].claimed_by = f})

ActiveImplCount ==
    Cardinality({id \in ImplIds : h[id].status \in ActiveStatuses})

BaseEligible(id) ==
    RankedSet(h[id].cap) \ h[id].exclude_families

\* KV-12 single definition of eligibility
EligibleFamilies(id) ==
    {f \in (BaseEligible(id) \ h[id].tried_families) : FamilyClaimedCount(f) < FamilyMaxWIP}

\* Active child review for (impl_id, round) (SR-22)
HasActiveReview(impl_id, r) ==
    \/ h[<<"V", impl_id[2], r>>].status \in {"ready", "claimed"}
    \/ h[<<"T", impl_id[2], r>>].status \in {"ready", "claimed"}

\* Strict KV-18 review-gate satisfaction predicate (never weakened by mutations)
StrictReviewGateSatisfied(impl_id) ==
    LET r   == h[impl_id].round
        dc  == h[impl_id].delivered_commit
        vid == <<"V", impl_id[2], r>>
        tid == <<"T", impl_id[2], r>>
        v   == h[vid]
        t   == h[tid]
        v_matches == v.status = "settled" /\ v.round = r /\ v.base_commit = dc
        t_matches == t.status = "settled" /\ t.round = r /\ t.base_commit = dc
    IN IF t_matches THEN
           /\ t.verdict = "approve"
           /\ ~(v_matches /\ v.verdict = "reject" /\ v.fidelity = "reproduced" /\ t.fidelity = "read")
       ELSE
           /\ v_matches
           /\ v.verdict = "approve"

\* Gate check used inside Settle (weakened to ignore round/base binding only under MutAllowStaleRoundReview)
ReviewGateSatisfied(impl_id) ==
    IF ~MutAllowStaleRoundReview THEN
        StrictReviewGateSatisfied(impl_id)
    ELSE
        \E r_any \in 1..MaxRounds :
            /\ h[<<"V", impl_id[2], r_any>>].status = "settled"
            /\ h[<<"V", impl_id[2], r_any>>].verdict = "approve"

ApprovingReviewCommits(impl_id) ==
    LET r   == h[impl_id].round
        vid == <<"V", impl_id[2], r>>
        tid == <<"T", impl_id[2], r>>
        vc  == IF h[vid].status = "settled" /\ h[vid].verdict = "approve" /\ h[vid].delivered_commit # NULL
               THEN h[vid].delivered_commit ELSE {}
        tc  == IF h[tid].status = "settled" /\ h[tid].verdict = "approve" /\ h[tid].delivered_commit # NULL
               THEN h[tid].delivered_commit ELSE {}
    IN vc \cup tc

\* Canonical (verdict, fidelity) pairs covering 100% of KV-18's gate & override truth table
ReviewOutcomes(id) ==
    IF HandoffKindOf(id) = "verify"
    THEN {<<"approve", "reproduced">>, <<"reject", "read">>, <<"reject", "reproduced">>}
    ELSE {<<"approve", "read">>, <<"approve", "reproduced">>, <<"reject", "reproduced">>}

WriteDisjointFromPeers(new_id, parent_id, scope) ==
    \A other \in AllIds :
        (other # new_id /\ other # parent_id /\ h[other].status \in ActiveStatuses)
        => (scope \cap h[other].write_scope = {})

-----------------------------------------------------------------------------
(* Potential Function Omega & Dershowitz-Manna Order (KV-23)               *)
-----------------------------------------------------------------------------

TupleOf(rec) ==
    << MaxRounds - rec.round,
       2 - StageNum(rec.kind),
       rec.child_budget,
       (MaxReoffers + 1) - rec.reoffer_count,
       PhaseNum(rec.status),
       IF rec.renew_count <= MaxRenewals THEN MaxRenewals - rec.renew_count ELSE 0 >>

LexLess(a, b) ==
    \/ a[1] < b[1]
    \/ (a[1] = b[1] /\ a[2] < b[2])
    \/ (a[1] = b[1] /\ a[2] = b[2] /\ a[3] < b[3])
    \/ (a[1] = b[1] /\ a[2] = b[2] /\ a[3] = b[3] /\ a[4] < b[4])
    \/ (a[1] = b[1] /\ a[2] = b[2] /\ a[3] = b[3] /\ a[4] = b[4] /\ a[5] < b[5])
    \/ (a[1] = b[1] /\ a[2] = b[2] /\ a[3] = b[3] /\ a[4] = b[4] /\ a[5] = b[5] /\ a[6] < b[6])

PsiStrictlyDecreases(h_old, h_new) ==
    LET ActOld == {id \in AllIds : h_old[id].status \in ActiveStatuses}
        ActNew == {id \in AllIds : h_new[id].status \in ActiveStatuses}
        Dropped == {id \in ActOld : id \notin ActNew \/ LexLess(TupleOf(h_new[id]), TupleOf(h_old[id]))}
    IN /\ Dropped # {}
       /\ \A id \in ActNew :
            \/ (id \in ActOld /\ TupleOf(h_new[id]) = TupleOf(h_old[id]))
            \/ (id \in Dropped)
            \/ (\E p \in Dropped : LexLess(TupleOf(h_new[id]), TupleOf(h_old[p])))

FailedSettleClearCount(h_map, i_head) ==
    Cardinality({id \in ImplIds : h_map[id].status = "delivered" /\ h_map[id].failed_settle_head # i_head})

BusStepTag(state_changed) ==
    IF state_changed \/ last_op # "bus_step" THEN "bus_step" ELSE "bus_step_dup"

-----------------------------------------------------------------------------
(* Crash Recovery on Entering bus.lock (KV-03, SM-4, SR-26)                *)
-----------------------------------------------------------------------------

RecoverPendingHead ==
    /\ pending_head # NULL
    /\ IF (IF pending_head.op = "land_green"
           THEN pending_head.commit \subseteq target_head
           ELSE pending_head.commit = int_head) THEN
           /\ IF pending_head.op = "settle" THEN
                  LET hid == pending_head.hid IN
                  /\ h' = [h EXCEPT ![hid].status = "settled", ![hid].zombies = {}]
                  /\ tested_commit' = pending_head.commit
                  /\ stm_status' = stm_status
                  /\ failed_land_commit' = failed_land_commit
              ELSE IF pending_head.op = "land_green" THEN
                  /\ h' = h
                  /\ tested_commit' = tested_commit
                  /\ stm_status' = "settled"
                  /\ failed_land_commit' = failed_land_commit
              ELSE \* "land_red"
                  /\ h' = h
                  /\ tested_commit' = tested_commit
                  /\ stm_status' = stm_status
                  /\ failed_land_commit' = pending_head.commit
           /\ pending_head' = NULL
       ELSE
           /\ pending_head' = NULL
           /\ UNCHANGED <<h, tested_commit, stm_status, failed_land_commit>>
    /\ last_op' = "env_recover"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   slice_count, int_head, in_flight_merge, land_waiting>>

-----------------------------------------------------------------------------
(* Protocol Transitions (§4.1 & §4.2)                                      *)
-----------------------------------------------------------------------------

\* §4.2 open(stm)
OpenStimulus ==
    /\ pending_head = NULL
    /\ stm_status = "unopened"
    /\ bus_mode # "incident"
    /\ stm_status' = "active"
    /\ slice_count' = 0
    /\ int_head' = target_head
    /\ tested_commit' = target_head
    /\ failed_land_commit' = NULL
    /\ last_op' = "open"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   pending_head, in_flight_merge, h, land_waiting>>

\* §4.1 delegate (implement) — KV-10, KV-11, KV-12, SM-6
DelegateImplement(slot, cap, scope) ==
    LET id == <<"I", slot>> IN
    /\ pending_head = NULL
    /\ stm_status = "active"
    /\ bus_mode # "incident"
    /\ ~draining
    /\ slot = slice_count + 1
    /\ slot <= ImplSlots
    /\ (MutUnboundedSlices \/ slice_count < MaxSlices)
    /\ ActiveImplCount < MaxWIPPerStimulus
    /\ h[id].status = "unused"
    /\ RankedSet(cap) # {}
    /\ WriteDisjointFromPeers(id, NULL, scope)
    /\ h' = [h EXCEPT ![id] = [BlankHandoff(id) EXCEPT
                !.status       = "ready",
                !.cap          = cap,
                !.base_commit  = int_head,
                !.write_scope  = scope,
                !.round        = 1,
                !.child_budget = 2]]
    /\ slice_count' = slice_count + 1
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, int_head, tested_commit, failed_land_commit, pending_head, in_flight_merge, land_waiting>>

\* §4.1 delegate (verify) — KV-11, SR-09
DelegateVerify(slot) ==
    LET pid  == <<"I", slot>>
        r    == h[pid].round
        vid  == <<"V", slot, r>>
        excl == {h[pid].claimed_by}
    IN
    /\ AllowReviews
    /\ pending_head = NULL
    /\ stm_status = "active"
    /\ bus_mode # "incident"
    /\ ~draining
    /\ h[pid].status = "delivered"
    /\ h[pid].child_budget = 2
    /\ h[vid].status = "unused"
    /\ (RankedSet(h[pid].cap) \ excl) # {}
    /\ h' = [h EXCEPT
                ![pid].child_budget = 1,
                ![vid] = [BlankHandoff(vid) EXCEPT
                    !.status           = "ready",
                    !.cap              = h[pid].cap,
                    !.exclude_families = excl,
                    !.base_commit      = h[pid].delivered_commit,
                    !.write_scope      = {},
                    !.round            = r,
                    !.child_budget     = 0]]
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit, failed_land_commit, pending_head, in_flight_merge, land_waiting>>

\* §4.1 delegate (tiebreak) — KV-11, SR-09, SR-13
DelegateTiebreak(slot) ==
    LET pid  == <<"I", slot>>
        r    == h[pid].round
        vid  == <<"V", slot, r>>
        tid  == <<"T", slot, r>>
        excl == {h[pid].claimed_by, h[vid].claimed_by}
    IN
    /\ AllowReviews
    /\ pending_head = NULL
    /\ stm_status = "active"
    /\ bus_mode # "incident"
    /\ ~draining
    /\ h[pid].status = "delivered"
    /\ h[pid].child_budget = 1
    /\ h[vid].status = "settled"
    /\ h[vid].round = r
    /\ h[vid].base_commit = h[pid].delivered_commit
    /\ h[tid].status = "unused"
    /\ (RankedSet(h[pid].cap) \ excl) # {}
    /\ h' = [h EXCEPT
                ![pid].child_budget = IF MutChildBudgetOnReview THEN 1 ELSE 0,
                ![tid] = [BlankHandoff(tid) EXCEPT
                    !.status           = "ready",
                    !.cap              = h[pid].cap,
                    !.exclude_families = excl,
                    !.base_commit      = h[pid].delivered_commit,
                    !.write_scope      = {},
                    !.round            = r,
                    !.child_budget     = 0]]
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit, failed_land_commit, pending_head, in_flight_merge, land_waiting>>

\* §4.1 claim — KV-05, KV-12, KV-13, KV-14, SR-32
Claim(id, f) ==
    LET new_epoch == IF MutDropClaimEpochIncrement
                     THEN (IF h[id].claim_epoch = 0 THEN 1 ELSE h[id].claim_epoch)
                     ELSE h[id].claim_epoch + 1
    IN
    /\ pending_head = NULL
    /\ stm_status = "active"
    /\ bus_mode # "incident"
    /\ ~draining
    /\ h[id].status = "ready"
    /\ f \in EligibleFamilies(id)
    /\ h' = [h EXCEPT
                ![id].status       = "claimed",
                ![id].claimed_by   = f,
                ![id].claim_epoch  = new_epoch,
                ![id].lease_fresh  = (MaxRenewals > 0 \/ MutUnboundedRenew \/ CapFaultsForLiveness),
                ![id].holder_fault = "none",
                ![id].renew_count  = 0]
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit, failed_land_commit, pending_head, in_flight_merge, land_waiting>>

\* §4.1 renew by current live holder — KV-13, KV-14 (saturates at MaxRenewals + 1 for finite lasso on Mut04)
Renew(id) ==
    /\ pending_head = NULL
    /\ h[id].status = "claimed"
    /\ h[id].holder_fault # "crashed"
    /\ (MutUnboundedRenew \/ h[id].renew_count < MaxRenewals)
    \* Mut04 retains its historical expire/renew lasso. Ordinary renewals
    \* can occur only before TickLease makes the lease expire.
    /\ IF MutUnboundedRenew THEN ~h[id].lease_fresh ELSE h[id].lease_fresh
    /\ h' = [h EXCEPT
                ![id].renew_count = IF @ <= MaxRenewals THEN @ + 1 ELSE @,
                ![id].lease_fresh = TRUE]
    /\ last_op' = BusStepTag(h[id].renew_count <= MaxRenewals)
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit, failed_land_commit, pending_head, in_flight_merge, land_waiting>>

\* §4.1 deliver (implement) by active holder — KV-07, KV-13, KV-14, KV-17 (including reflexive base_commit when is_noop)
DeliverImplement(id, gate_fires, is_noop) ==
    LET w_base == IF h[id].delivered_commit # NULL THEN h[id].delivered_commit \cup h[id].base_commit ELSE h[id].base_commit
        cmt    == IF is_noop THEN w_base ELSE w_base \cup {CommitAtom(id, h[id].round, h[id].claim_epoch)}
        req    == AllowReviews /\ (gate_fires \/ (bus_mode # "cruise") \/ (h[id].round > 1))
    IN
    /\ pending_head = NULL
    /\ HandoffKindOf(id) = "implement"
    /\ h[id].status = "claimed"
    /\ h[id].holder_fault = "none"
    /\ (~is_noop \/ AllowEmptyDeliver)
    /\ h' = [h EXCEPT
                ![id].status           = "delivered",
                ![id].delivered_commit = cmt,
                ![id].requires_verify  = req,
                ![id].lease_fresh      = FALSE,
                ![id].renew_count      = 0]
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit, failed_land_commit, pending_head, in_flight_merge, land_waiting>>

\* §4.1 deliver (verify | tiebreak -> straight to settled!) by active holder — SR-09, KV-17
DeliverReview(id, verd, fid) ==
    LET cmt == IF verd = "approve"
               THEN h[id].base_commit \cup {CommitAtom(id, h[id].round, h[id].claim_epoch)}
               ELSE h[id].base_commit
    IN
    /\ pending_head = NULL
    /\ HandoffKindOf(id) \in {"verify", "tiebreak"}
    /\ verd \in {"approve", "reject"}
    /\ fid \in {"read", "reproduced"}
    /\ h[id].status = "claimed"
    /\ h[id].holder_fault = "none"
    /\ h' = [h EXCEPT
                ![id].status           = "settled",
                ![id].verdict          = verd,
                ![id].fidelity         = fid,
                ![id].delivered_commit = cmt,
                ![id].lease_fresh      = FALSE,
                ![id].renew_count      = 0,
                ![id].tried_families   = {},
                ![id].zombies          = {}]
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit, failed_land_commit, pending_head, in_flight_merge, land_waiting>>

\* Shared KV-15 transition helper for expire, fail, and release
ReofferOrDLQ(id, inc_reoffer) ==
    LET new_reoffer == IF inc_reoffer THEN h[id].reoffer_count + 1 ELSE h[id].reoffer_count
        tried1      == h[id].tried_families \cup {h[id].claimed_by}
        zombies1    == h[id].zombies \cup {<<h[id].claimed_by, h[id].claim_epoch>>}
        base_el     == BaseEligible(id)
        exhausted   == (base_el \ tried1) = {}
        can_reoffer ==
            /\ new_reoffer <= MaxReoffers
            /\ base_el # {}
            /\ (~MutBanTriedFamilies \/ ~exhausted)
        next_tried  == IF exhausted /\ ~MutBanTriedFamilies THEN {} ELSE tried1
    IN IF can_reoffer THEN
           [h EXCEPT
               ![id].status         = "ready",
               ![id].claimed_by     = NULL,
               ![id].reoffer_count  = new_reoffer,
               ![id].tried_families = next_tried,
               ![id].lease_fresh    = FALSE,
               ![id].holder_fault   = "none",
               ![id].renew_count    = 0,
               ![id].zombies        = zombies1]
       ELSE
           [h EXCEPT
               ![id].status         = "dlq",
               ![id].reoffer_count  = new_reoffer,
               ![id].tried_families = tried1,
               ![id].lease_fresh    = FALSE,
               ![id].holder_fault   = "none",
               ![id].zombies        = {}]

\* Escalation cascade helper (KV-20, SM-3)
CascadeEscalateHandoffs(trigger_id) ==
    [x \in AllIds |->
        IF x = trigger_id THEN [h[x] EXCEPT !.status = "escalated", !.zombies = {}]
        ELSE IF ~MutDropEscalationCascade /\ h[x].status \in ActiveStatuses
             THEN [h[x] EXCEPT !.status = "escalated", !.zombies = {}]
        ELSE h[x]]

\* --- Deposed zombie worker attacks across all five KV-13 fenced verbs (TR-11) ---
ZombieFenceBypassed(id, zf, ze) ==
    MutDropDeliverEpochCheck \/ (h[id].claimed_by = zf /\ h[id].claim_epoch = ze)

ZombieDeliver(id, zf, ze) ==
    LET cmt == h[id].base_commit \cup {90000 + ze} IN
    /\ pending_head = NULL
    /\ <<zf, ze>> \in h[id].zombies
    /\ h[id].status = "claimed"
    /\ ZombieFenceBypassed(id, zf, ze)
    /\ IF HandoffKindOf(id) = "implement" THEN
           h' = [h EXCEPT
                   ![id].status           = "delivered",
                   ![id].delivered_commit = cmt,
                   ![id].zombie_mutated   = TRUE]
       ELSE
           h' = [h EXCEPT
                   ![id].status           = "settled",
                   ![id].verdict          = "approve",
                   ![id].fidelity         = "read",
                   ![id].delivered_commit = cmt,
                   ![id].zombie_mutated   = TRUE]
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit, failed_land_commit, pending_head, in_flight_merge, land_waiting>>

ZombieRenew(id, zf, ze) ==
    /\ pending_head = NULL
    /\ <<zf, ze>> \in h[id].zombies
    /\ h[id].status = "claimed"
    /\ h[id].renew_count < MaxRenewals
    /\ ZombieFenceBypassed(id, zf, ze)
    /\ h' = [h EXCEPT
                ![id].renew_count    = @ + 1,
                ![id].lease_fresh    = TRUE,
                ![id].zombie_mutated = TRUE]
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit, failed_land_commit, pending_head, in_flight_merge, land_waiting>>

ZombieReleaseOrFail(id, zf, ze) ==
    LET h1 == ReofferOrDLQ(id, TRUE) IN
    /\ pending_head = NULL
    /\ <<zf, ze>> \in h[id].zombies
    /\ h[id].status = "claimed"
    /\ ZombieFenceBypassed(id, zf, ze)
    /\ h' = [h1 EXCEPT ![id].zombie_mutated = TRUE]
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit, failed_land_commit, pending_head, in_flight_merge, land_waiting>>

ZombieEscalate(id, zf, ze) ==
    LET h1 == CascadeEscalateHandoffs(id) IN
    /\ pending_head = NULL
    /\ stm_status = "active"
    /\ <<zf, ze>> \in h[id].zombies
    /\ h[id].status = "claimed"
    /\ ZombieFenceBypassed(id, zf, ze)
    /\ stm_status' = "escalated"
    /\ h' = [h1 EXCEPT ![id].zombie_mutated = TRUE]
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   slice_count, int_head, tested_commit, failed_land_commit, pending_head, in_flight_merge, land_waiting>>

\* §4.1 release / fail — KV-13, KV-15, SR-07
ReleaseOrFail(id, is_release) ==
    /\ pending_head = NULL
    /\ h[id].status = "claimed"
    /\ h[id].holder_fault = "none"
    /\ h' = ReofferOrDLQ(id, ~(is_release /\ MutReleaseNoReofferCount))
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit, failed_land_commit, pending_head, in_flight_merge, land_waiting>>

\* §4.1 expire — KV-14, KV-15, SR-06
Expire(id) ==
    /\ ~MutDisableExpire
    /\ pending_head = NULL
    /\ h[id].status = "claimed"
    /\ ~h[id].lease_fresh
    /\ h' = ReofferOrDLQ(id, TRUE)
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit, failed_land_commit, pending_head, in_flight_merge, land_waiting>>

-----------------------------------------------------------------------------
(* Two-Phase Settle & Land Under merge.lock -> bus.lock (KV-03, KV-19)     *)
-----------------------------------------------------------------------------

\* KV-19.1: until a slice has settled, settle and rework start from the current target
NoSettledSlice == \A id \in ImplIds : h[id].status # "settled"
SettleBase == IF NoSettledSlice /\ ~MutKeepStaleBase THEN target_head ELSE int_head

\* §4.1 / KV-19.1 Phase 1: verify pre-guards, snapshot H_0, epoch, child_budget & merged commit, acquire merge.lock
SettleBegin(id) ==
    LET merged == SettleBase \cup h[id].delivered_commit \cup ApprovingReviewCommits(id) IN
    /\ pending_head = NULL
    /\ in_flight_merge = NULL
    /\ id \in ImplIds
    /\ stm_status = "active"
    /\ bus_mode # "incident"
    /\ h[id].status = "delivered"
    /\ (MutAllowStaleRoundReview \/ ~HasActiveReview(id, h[id].round))
    /\ (MutDropFailedSettleGuard \/ int_head # h[id].failed_settle_head)
    /\ (~h[id].requires_verify \/ ReviewGateSatisfied(id))
    /\ in_flight_merge' = [
           op          |-> "settle",
           hid         |-> id,
           snap_head   |-> int_head,
           snap_target |-> {},
           snap_epoch  |-> h[id].claim_epoch,
           snap_budget |-> h[id].child_budget,
           fast_path   |-> FALSE,
           merged      |-> merged]
    /\ last_op' = "env_merge_begin"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit, failed_land_commit, pending_head, h, land_waiting>>

\* KV-19.1 (0.1.1) bus.lock re-check predicate (exact spec wording; M15 drops E_0 check, M16 drops B_0 check)
SettleRecheckHolds ==
    LET id == in_flight_merge.hid IN
    /\ bus_mode # "incident"
    /\ stm_status = "active"
    /\ h[id].status = "delivered"
    /\ (MutDropSettleEpochRecheck \/ h[id].claim_epoch = in_flight_merge.snap_epoch)
    /\ (MutDropSettleBudgetRecheck \/ h[id].child_budget = in_flight_merge.snap_budget)
    /\ (MutAllowStaleRoundReview \/ ~HasActiveReview(id, h[id].round))
    /\ int_head = in_flight_merge.snap_head

\* §4.1 / KV-19.1 Phase 2: acquire bus.lock, re-check guards, commit green/crash/red, release merge.lock
SettleCommit(tests_pass, crash_phase) ==
    LET id     == in_flight_merge.hid
        merged == in_flight_merge.merged
        h0     == in_flight_merge.snap_head
    IN
    /\ pending_head = NULL
    /\ in_flight_merge # NULL
    /\ in_flight_merge.op = "settle"
    /\ (MutDropCommitRecheck \/ SettleRecheckHolds)
    /\ in_flight_merge' = NULL
    /\ IF tests_pass THEN
           IF crash_phase = "none" THEN
               /\ int_head' = merged
               /\ tested_commit' = merged
               /\ h' = [h EXCEPT ![id].status = "settled", ![id].zombies = {}]
               /\ pending_head' = NULL
               /\ crash_used' = crash_used
               /\ last_op' = "bus_step"
           ELSE IF crash_phase = "before_ref" THEN
               /\ AllowCrashes /\ (~CapFaultsForLiveness \/ ~crash_used)
               /\ int_head' = int_head
               /\ tested_commit' = tested_commit
               /\ h' = h
               /\ pending_head' = [op |-> "settle", commit |-> merged, hid |-> id, ref_written |-> FALSE]
               /\ crash_used' = IF CapFaultsForLiveness THEN TRUE ELSE FALSE
               /\ last_op' = "env_crash"
           ELSE \* "after_ref"
               /\ AllowCrashes /\ (~CapFaultsForLiveness \/ ~crash_used)
               /\ int_head' = merged
               /\ tested_commit' = tested_commit
               /\ h' = h
               /\ pending_head' = [op |-> "settle", commit |-> merged, hid |-> id, ref_written |-> TRUE]
               /\ crash_used' = IF CapFaultsForLiveness THEN TRUE ELSE FALSE
               /\ last_op' = "env_crash"
       ELSE
           /\ crash_phase = "none"
           /\ int_head' = int_head
           /\ tested_commit' = tested_commit
           /\ h' = [h EXCEPT ![id].failed_settle_head = h0]
           /\ pending_head' = NULL
           /\ crash_used' = crash_used
           /\ last_op' = "bus_step"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used,
                   stm_status, slice_count, failed_land_commit, land_waiting>>

\* §4.2 / KV-19.2 (0.1.2) Phase 1: acquire merge.lock, then under bus.lock verify §4.2 guards and snapshot I & T
LandGuards ==
    /\ stm_status = "active"
    /\ bus_mode # "incident"
    /\ \A id \in AllIds : h[id].status \notin ActiveStatuses
    /\ \E id \in ImplIds : h[id].status = "settled"
    /\ tested_commit = int_head
    /\ (MutDropFailedLandGuard \/ int_head # failed_land_commit)

LandBegin ==
    LET fp     == MutLandSkipsRetest \/ (target_head \subseteq int_head)
        merged == int_head \cup target_head
    IN
    /\ ~MutPreLockLandVerify
    /\ pending_head = NULL
    /\ in_flight_merge = NULL
    /\ LandGuards
    /\ in_flight_merge' = [
           op          |-> "land",
           hid         |-> NULL,
           snap_head   |-> int_head,
           snap_target |-> target_head,
           snap_epoch  |-> 0,
           snap_budget |-> 0,
           fast_path   |-> fp,
           merged      |-> merged]
    /\ last_op' = "env_merge_begin"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit, failed_land_commit, pending_head, h, land_waiting>>

\* Mut19 (TR-22): pre-0.1.2 order — verify §4.2 guards under bus.lock BEFORE waiting for merge.lock
LandVerifyPreLock ==
    /\ MutPreLockLandVerify
    /\ ~land_waiting
    /\ pending_head = NULL
    /\ LandGuards
    /\ land_waiting' = TRUE
    /\ last_op' = "env_merge_begin"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit, failed_land_commit,
                   pending_head, in_flight_merge, h>>

\* Mut19 (TR-22): acquire merge.lock later and snapshot I, T without re-verifying LandGuards under bus.lock
LandBeginPreLock ==
    LET fp     == (target_head \subseteq int_head)
        merged == int_head \cup target_head
    IN
    /\ MutPreLockLandVerify
    /\ land_waiting
    /\ pending_head = NULL
    /\ in_flight_merge = NULL
    /\ in_flight_merge' = [
           op          |-> "land",
           hid         |-> NULL,
           snap_head   |-> int_head,
           snap_target |-> target_head,
           snap_epoch  |-> 0,
           snap_budget |-> 0,
           fast_path   |-> fp,
           merged      |-> merged]
    /\ land_waiting' = FALSE
    /\ last_op' = "env_merge_begin"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit, failed_land_commit,
                   pending_head, h>>

\* KV-19.2 bus.lock re-check predicate (exact spec wording)
LandRecheckHolds ==
    /\ bus_mode # "incident"
    /\ stm_status = "active"
    /\ \A id \in AllIds : h[id].status \notin ActiveStatuses
    /\ target_head = in_flight_merge.snap_target

\* §4.2 / KV-19.2 Phase 2: acquire bus.lock, re-check guards, commit green/conflict/red (+ TR-14 red kill points)
LandCommit(outcome, crash_phase) ==
    LET fp     == in_flight_merge.fast_path
        merged == in_flight_merge.merged
    IN
    /\ pending_head = NULL
    /\ in_flight_merge # NULL
    /\ in_flight_merge.op = "land"
    /\ (MutDropCommitRecheck \/ LandRecheckHolds)
    /\ in_flight_merge' = NULL
    /\ IF fp THEN
           /\ outcome = "green"
           /\ IF crash_phase = "none" THEN
                  /\ target_head' = merged
                  /\ int_head' = int_head
                  /\ tested_commit' = tested_commit
                  /\ stm_status' = "settled"
                  /\ failed_land_commit' = failed_land_commit
                  /\ h' = h
                  /\ pending_head' = NULL
                  /\ crash_used' = crash_used
                  /\ last_op' = "bus_step"
              ELSE IF crash_phase = "before_ref" THEN
                  /\ AllowCrashes /\ (~CapFaultsForLiveness \/ ~crash_used)
                  /\ target_head' = target_head
                  /\ int_head' = int_head
                  /\ tested_commit' = tested_commit
                  /\ stm_status' = stm_status
                  /\ failed_land_commit' = failed_land_commit
                  /\ h' = h
                  /\ pending_head' = [op |-> "land_green", commit |-> merged, hid |-> NULL, ref_written |-> FALSE]
                  /\ crash_used' = IF CapFaultsForLiveness THEN TRUE ELSE FALSE
                  /\ last_op' = "env_crash"
              ELSE \* "after_ref"
                  /\ AllowCrashes /\ (~CapFaultsForLiveness \/ ~crash_used)
                  /\ target_head' = merged
                  /\ int_head' = int_head
                  /\ tested_commit' = tested_commit
                  /\ stm_status' = stm_status
                  /\ failed_land_commit' = failed_land_commit
                  /\ h' = h
                  /\ pending_head' = [op |-> "land_green", commit |-> merged, hid |-> NULL, ref_written |-> TRUE]
                  /\ crash_used' = IF CapFaultsForLiveness THEN TRUE ELSE FALSE
                  /\ last_op' = "env_crash"
       ELSE
           IF outcome = "conflict" THEN
               /\ crash_phase = "none"
               /\ target_head' = target_head
               /\ int_head' = int_head
               /\ tested_commit' = tested_commit
               /\ stm_status' = "escalated"
               /\ failed_land_commit' = failed_land_commit
               /\ h' = CascadeEscalateHandoffs(NULL)
               /\ pending_head' = NULL
               /\ crash_used' = crash_used
               /\ last_op' = "bus_step"
           ELSE IF outcome = "green" THEN
               IF crash_phase = "none" THEN
                   /\ target_head' = merged
                   /\ int_head' = IF MutTwoRefGreenLand THEN merged ELSE int_head
                   /\ tested_commit' = IF MutTwoRefGreenLand THEN merged ELSE tested_commit
                   /\ stm_status' = "settled"
                   /\ failed_land_commit' = failed_land_commit
                   /\ h' = h
                   /\ pending_head' = NULL
                   /\ crash_used' = crash_used
                   /\ last_op' = "bus_step"
               ELSE IF crash_phase = "before_ref" THEN
                   /\ AllowCrashes /\ (~CapFaultsForLiveness \/ ~crash_used)
                   /\ target_head' = target_head
                   /\ int_head' = IF MutTwoRefGreenLand THEN merged ELSE int_head
                   /\ tested_commit' = tested_commit
                   /\ stm_status' = stm_status
                   /\ failed_land_commit' = failed_land_commit
                   /\ h' = h
                   /\ pending_head' = [op |-> "land_green", commit |-> merged, hid |-> NULL, ref_written |-> FALSE]
                   /\ crash_used' = IF CapFaultsForLiveness THEN TRUE ELSE FALSE
                   /\ last_op' = "env_crash"
               ELSE \* "after_ref"
                   /\ AllowCrashes /\ (~CapFaultsForLiveness \/ ~crash_used)
                   /\ target_head' = merged
                   /\ int_head' = IF MutTwoRefGreenLand THEN merged ELSE int_head
                   /\ tested_commit' = tested_commit
                   /\ stm_status' = stm_status
                   /\ failed_land_commit' = failed_land_commit
                   /\ h' = h
                   /\ pending_head' = [op |-> "land_green", commit |-> merged, hid |-> NULL, ref_written |-> TRUE]
                   /\ crash_used' = IF CapFaultsForLiveness THEN TRUE ELSE FALSE
                   /\ last_op' = "env_crash"
           ELSE \* outcome = "red"
               /\ target_head' = target_head
               /\ tested_commit' = tested_commit
               /\ IF ~MutUnboundedSlices /\ slice_count >= MaxSlices THEN
                      /\ crash_phase = "none"
                      /\ int_head' = int_head
                      /\ stm_status' = "escalated"
                      /\ failed_land_commit' = failed_land_commit
                      /\ h' = CascadeEscalateHandoffs(NULL)
                      /\ pending_head' = NULL
                      /\ crash_used' = crash_used
                      /\ last_op' = "bus_step"
                  ELSE
                      /\ stm_status' = "active"
                      /\ h' = h
                      /\ IF crash_phase = "none" THEN
                             /\ int_head' = merged
                             /\ failed_land_commit' = merged
                             /\ pending_head' = NULL
                             /\ crash_used' = crash_used
                             /\ last_op' = "bus_step"
                         ELSE IF crash_phase = "before_ref" THEN
                             /\ AllowCrashes /\ (~CapFaultsForLiveness \/ ~crash_used)
                             /\ int_head' = int_head
                             /\ failed_land_commit' = failed_land_commit
                             /\ pending_head' = [op |-> "land_red", commit |-> merged, hid |-> NULL, ref_written |-> FALSE]
                             /\ crash_used' = IF CapFaultsForLiveness THEN TRUE ELSE FALSE
                             /\ last_op' = "env_crash"
                         ELSE \* "after_ref"
                             /\ AllowCrashes /\ (~CapFaultsForLiveness \/ ~crash_used)
                             /\ int_head' = merged
                             /\ failed_land_commit' = failed_land_commit
                             /\ pending_head' = [op |-> "land_red", commit |-> merged, hid |-> NULL, ref_written |-> TRUE]
                             /\ crash_used' = IF CapFaultsForLiveness THEN TRUE ELSE FALSE
                             /\ last_op' = "env_crash"
    /\ UNCHANGED <<bus_mode, draining, ext_drifted, halt_used, drain_used, slice_count, land_waiting>>

\* KV-19 refusal on bus.lock re-check mismatch: zero .kvasir/ state, git ref, or seq mutation
MergeRefuse ==
    /\ pending_head = NULL
    /\ in_flight_merge # NULL
    /\ ~MutDropCommitRecheck
    /\ IF in_flight_merge.op = "settle" THEN ~SettleRecheckHolds ELSE ~LandRecheckHolds
    /\ in_flight_merge' = NULL
    /\ last_op' = "env_merge_refuse"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit, failed_land_commit, pending_head, h, land_waiting>>

-----------------------------------------------------------------------------
(* Rework & Escalation (§4.1 & §4.2, TR-06)                                *)
-----------------------------------------------------------------------------

\* §4.1 rework — KV-11, KV-19, SR-20, SR-22, SR-23
Rework(id) ==
    /\ pending_head = NULL
    /\ id \in ImplIds
    /\ stm_status = "active"
    /\ bus_mode # "incident"
    /\ h[id].status = "delivered"
    /\ (MutAllowStaleRoundReview \/ ~HasActiveReview(id, h[id].round))
    /\ h[id].round < MaxRounds
    /\ h' = [h EXCEPT
                ![id].status             = "ready",
                ![id].round              = @ + 1,
                ![id].child_budget       = 2,
                ![id].requires_verify    = FALSE,
                ![id].base_commit        = IF h[id].failed_settle_head # NULL /\ ~MutKeepStaleBase
                                            THEN SettleBase ELSE @,
                ![id].failed_settle_head = NULL,
                ![id].claimed_by         = NULL,
                ![id].lease_fresh        = FALSE,
                ![id].holder_fault       = "none",
                ![id].reoffer_count      = 0,
                ![id].tried_families     = {},
                ![id].zombies            = @ \cup {<<h[id].claimed_by, h[id].claim_epoch>>}]
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit, failed_land_commit, pending_head, in_flight_merge, land_waiting>>

\* §4.1 escalate (handoff, by stm.owner or human) — KV-20, TR-06
EscalateHandoff(id) ==
    /\ pending_head = NULL
    /\ stm_status = "active"
    /\ h[id].status \in ActiveStatuses
    /\ stm_status' = "escalated"
    /\ h' = CascadeEscalateHandoffs(id)
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   slice_count, int_head, tested_commit, failed_land_commit, pending_head, in_flight_merge, land_waiting>>

\* §4.1 escalate (handoff, by current live claimed_by holder) — KV-13, KV-20, TR-06
EscalateByHolder(id) ==
    /\ pending_head = NULL
    /\ stm_status = "active"
    /\ h[id].status = "claimed"
    /\ h[id].holder_fault = "none"
    /\ stm_status' = "escalated"
    /\ h' = CascadeEscalateHandoffs(id)
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   slice_count, int_head, tested_commit, failed_land_commit, pending_head, in_flight_merge, land_waiting>>

\* §4.2 escalate (stimulus-level, by stm.owner or human) — KV-20, SR-24, TR-06
EscalateStimulus ==
    /\ pending_head = NULL
    /\ stm_status = "active"
    /\ stm_status' = "escalated"
    /\ h' = CascadeEscalateHandoffs(NULL)
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   slice_count, int_head, tested_commit, failed_land_commit, pending_head, in_flight_merge, land_waiting>>

-----------------------------------------------------------------------------
(* Mode, Drain & Environment Fault / Clock Actions (TR-13)                 *)
-----------------------------------------------------------------------------

\* §4.2 halt — KV-07, KV-08 (accepted from any bus_mode, including incident)
Halt ==
    /\ AllowHalt
    /\ pending_head = NULL
    /\ (~CapFaultsForLiveness \/ ~halt_used)
    /\ bus_mode' = "incident"
    /\ halt_used' = IF CapFaultsForLiveness THEN TRUE ELSE FALSE
    /\ last_op' = "env_halt"
    /\ UNCHANGED <<draining, target_head, ext_drifted, drain_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit,
                   failed_land_commit, pending_head, in_flight_merge, h, land_waiting>>

Resume(new_mode) ==
    /\ pending_head = NULL
    /\ bus_mode = "incident"
    /\ new_mode \in {"cruise", "strict"}
    /\ bus_mode' = new_mode
    /\ last_op' = "env_resume"
    /\ UNCHANGED <<draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit,
                   failed_land_commit, pending_head, in_flight_merge, h, land_waiting>>

ShiftDeadline(old, utc, due) ==
    IF MutKeepDeadlines THEN due ELSE IF due < old - utc THEN 0 ELSE due - (old - utc)

Remaining(due, now) == IF due > now THEN due - now ELSE 0

\* Finite arithmetic refinement of the lease/backoff abstraction. Exercise both
\* overdue and live deadlines, including a jump longer than a full TTL.
KV16_ResetRemaining ==
    \A old \in 0..4 : \A utc \in 0..old, due \in 0..8 :
        Remaining(ShiftDeadline(old, utc, due), utc) = Remaining(due, old)

\* Freshness is relative, so shifting the clock cannot extend or revive a lease.
ResetLease(fresh) == ShiftDeadline(4, 1, IF fresh THEN 5 ELSE 4) > 1

DrainStart ==
    /\ AllowDrain
    /\ pending_head = NULL
    /\ (~CapFaultsForLiveness \/ ~drain_used)
    /\ ~draining
    /\ (\E id \in AllIds : h[id].status = "claimed" \/ h[id].reoffer_count > 0)
    /\ draining' = TRUE
    /\ h' = [id \in AllIds |-> [h[id] EXCEPT !.lease_fresh = ResetLease(@)]]
    /\ drain_used' = IF CapFaultsForLiveness THEN TRUE ELSE FALSE
    /\ last_op' = "env_drain"
    /\ UNCHANGED <<bus_mode, target_head, ext_drifted, halt_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit,
                   failed_land_commit, pending_head, in_flight_merge, land_waiting>>

DrainExpire ==
    /\ pending_head = NULL
    /\ draining
    /\ draining' = FALSE
    /\ last_op' = "env_drain_end"
    /\ UNCHANGED <<bus_mode, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit,
                   failed_land_commit, pending_head, in_flight_merge, h, land_waiting>>

TickLease(id) ==
    /\ pending_head = NULL
    /\ h[id].status = "claimed"
    /\ h[id].lease_fresh
    /\ h' = [h EXCEPT ![id].lease_fresh = FALSE]
    /\ last_op' = "env_tick"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit,
                   failed_land_commit, pending_head, in_flight_merge, land_waiting>>

InjectWorkerFault(id, fault) ==
    /\ CapFaultsForLiveness
    /\ pending_head = NULL
    /\ h[id].status = "claimed"
    /\ h[id].holder_fault = "none"
    /\ (fault = "crashed" \/ (fault = "renew_loop" /\ (MaxRenewals > 0 \/ MutUnboundedRenew)))
    /\ h' = [h EXCEPT ![id].holder_fault = fault]
    /\ last_op' = "env_fault"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit,
                   failed_land_commit, pending_head, in_flight_merge, land_waiting>>

ExternalTargetAdvance ==
    /\ AllowTargetDrift
    /\ ~ext_drifted
    /\ stm_status = "active"
    /\ target_head' = target_head \cup {1}
    /\ ext_drifted' = TRUE
    /\ last_op' = "env_ext"
    /\ UNCHANGED <<bus_mode, draining, halt_used, drain_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit,
                   failed_land_commit, pending_head, in_flight_merge, h, land_waiting>>

Terminated ==
    /\ pending_head = NULL
    /\ in_flight_merge = NULL
    /\ stm_status \in {"settled", "escalated"}
    /\ last_op' = "terminated"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, slice_count, int_head, tested_commit,
                   failed_land_commit, pending_head, in_flight_merge, h, land_waiting>>

-----------------------------------------------------------------------------
(* Initial State & Next-State Relation                                     *)
-----------------------------------------------------------------------------

Init ==
    /\ bus_mode = "cruise"
    /\ draining = FALSE
    /\ target_head = {0}
    /\ ext_drifted = FALSE
    /\ halt_used = FALSE
    /\ drain_used = FALSE
    /\ crash_used = FALSE
    /\ stm_status = "unopened"
    /\ slice_count = 0
    /\ int_head = {}
    /\ tested_commit = NULL
    /\ failed_land_commit = NULL
    /\ pending_head = NULL
    /\ in_flight_merge = NULL
    /\ h = [id \in AllIds |-> BlankHandoff(id)]
    /\ last_op = "init"
    /\ land_waiting = FALSE

\* Named per-verb zombie action wrappers so TLC prints exact action labels on traces (TR-28 remainder)
ZombieDeliverAny(id) == \E z \in h[id].zombies : ZombieDeliver(id, z[1], z[2])
ZombieRenewAny(id) == \E z \in h[id].zombies : ZombieRenew(id, z[1], z[2])
ZombieReleaseOrFailAny(id) == \E z \in h[id].zombies : ZombieReleaseOrFail(id, z[1], z[2])
ZombieEscalateAny(id) == \E z \in h[id].zombies : ZombieEscalate(id, z[1], z[2])

Next ==
    \/ RecoverPendingHead
    \/ OpenStimulus
    \/ \E s \in 1..ImplSlots, cap \in CapSet, sc \in NonEmptyScopes : DelegateImplement(s, cap, sc)
    \/ \E s \in 1..ImplSlots : DelegateVerify(s)
    \/ \E s \in 1..ImplSlots : DelegateTiebreak(s)
    \/ \E id \in AllIds, f \in Families : Claim(id, f)
    \/ \E id \in AllIds : Renew(id)
    \/ \E id \in ImplIds,
          gf \in (IF AllowReviews THEN BOOLEAN ELSE {FALSE}),
          np \in (IF AllowEmptyDeliver THEN BOOLEAN ELSE {FALSE}) :
        DeliverImplement(id, gf, np)
    \/ \E id \in (VerifyIds \cup TiebreakIds) : \E vf \in ReviewOutcomes(id) :
        DeliverReview(id, vf[1], vf[2])
    \/ \E id \in AllIds : ZombieDeliverAny(id)
    \/ \E id \in AllIds : ZombieRenewAny(id)
    \/ \E id \in AllIds : ZombieReleaseOrFailAny(id)
    \/ \E id \in AllIds : ZombieEscalateAny(id)
    \/ \E id \in AllIds, ir \in (IF MutReleaseNoReofferCount THEN BOOLEAN ELSE {TRUE}) : ReleaseOrFail(id, ir)
    \/ \E id \in AllIds : Expire(id)
    \/ \E id \in ImplIds : SettleBegin(id)
    \/ \E tp \in BOOLEAN, cp \in {"none", "before_ref", "after_ref"} : SettleCommit(tp, cp)
    \/ LandBegin
    \/ LandVerifyPreLock
    \/ LandBeginPreLock
    \/ \E out \in {"green", "red", "conflict"}, cp \in {"none", "before_ref", "after_ref"} : LandCommit(out, cp)
    \/ MergeRefuse
    \/ \E id \in ImplIds : Rework(id)
    \/ \E id \in AllIds : EscalateHandoff(id)
    \/ \E id \in AllIds : EscalateByHolder(id)
    \/ EscalateStimulus
    \/ Halt
    \/ \E m \in {"cruise", "strict"} : Resume(m)
    \/ DrainStart
    \/ DrainExpire
    \/ \E id \in AllIds : TickLease(id)
    \/ \E id \in AllIds, flt \in {"crashed", "renew_loop"} : InjectWorkerFault(id, flt)
    \/ ExternalTargetAdvance
    \/ Terminated


-----------------------------------------------------------------------------
(* Fair Progress Actions for KV-24 Liveness (TR-07, TR-08)                 *)
-----------------------------------------------------------------------------

DefaultCap == IF "cap3" \in CapSet THEN "cap3" ELSE "cap2"

\* Review gate cannot be satisfied in the current round without rework or escalation
ReviewStuck(id) ==
    /\ h[id].requires_verify
    /\ ~ReviewGateSatisfied(id)
    /\ ~HasActiveReview(id, h[id].round)
    /\ h[<<"V", id[2], h[id].round>>].status \in {"settled", "dlq"}
    /\ (   h[id].child_budget = 0
        \/ h[<<"V", id[2], h[id].round>>].status = "dlq"
        \/ (RankedSet(h[id].cap) \ {h[id].claimed_by, h[<<"V", id[2], h[id].round>>].claimed_by}) = {})

\* TR-07: In Fairness, escalate applies only when no non-escalate owner progress verb is enabled
EscalateHandoffStuck(id) ==
    /\ in_flight_merge = NULL
    /\ bus_mode # "incident"
    /\ id \in ImplIds
    /\ h[id].status = "delivered"
    /\ ~HasActiveReview(id, h[id].round)
    /\ h[id].round = MaxRounds
    /\ (h[id].failed_settle_head = int_head \/ ReviewStuck(id))
    /\ EscalateHandoff(id)

EscalateStimulusStuck ==
    /\ in_flight_merge = NULL
    /\ bus_mode # "incident"
    /\ \A id \in AllIds : h[id].status \notin ActiveStatuses
    /\ slice_count >= MaxSlices
    /\ ((~(\E id \in ImplIds : h[id].status = "settled")) \/ (int_head = failed_land_commit))
    /\ EscalateStimulus

OwnerFairStep ==
    \/ \E s \in 1..MaxSlices :
        LET sc == IF s = 1 THEN {CHOOSE x \in Scopes : TRUE}
                  ELSE IF Cardinality(Scopes) > 1
                       THEN {CHOOSE y \in Scopes : y # (CHOOSE x \in Scopes : TRUE)}
                       ELSE {CHOOSE x \in Scopes : TRUE}
        IN /\ (slice_count = 0 \/ int_head = failed_land_commit \/ ~(\E i \in ImplIds : h[i].status \in {"settled", "ready", "claimed", "delivered"}))
           /\ DelegateImplement(s, DefaultCap, sc)
    \/ \E s \in 1..MaxSlices :
        /\ h[<<"I", s>>].requires_verify
        /\ ~ReviewGateSatisfied(<<"I", s>>)
        /\ DelegateVerify(s)
    \/ \E s \in 1..MaxSlices :
        /\ h[<<"I", s>>].requires_verify
        /\ ~ReviewGateSatisfied(<<"I", s>>)
        /\ DelegateTiebreak(s)
    \/ \E id \in ImplIds : SettleBegin(id)
    \/ \E id \in ImplIds :
        /\ (h[id].failed_settle_head = int_head \/ ReviewStuck(id))
        /\ Rework(id)
    \/ \E id \in ImplIds : EscalateHandoffStuck(id)
    \/ EscalateStimulusStuck
    \/ LandBegin

LiveWorkerDeliver(id) ==
    IF HandoffKindOf(id) = "implement"
    THEN DeliverImplement(id, FALSE, FALSE)
    ELSE DeliverReview(id, "approve", "reproduced")

\* TR-08 & TR-26: Environment & worker weak fairness (WF_vars(Expire) only; no SF_vars or WedgedRenewStep)
EnvWorkerFairness ==
    /\ WF_vars(RecoverPendingHead)
    /\ WF_vars(OpenStimulus)
    /\ WF_vars(DrainExpire)
    /\ WF_vars(Resume("cruise"))
    /\ WF_vars(SettleCommit(TRUE, "none"))
    /\ WF_vars(LandCommit("green", "none"))
    /\ WF_vars(MergeRefuse)
    /\ \A id \in ReachableIds :
        /\ WF_vars(\E f \in Families : Claim(id, f))
        /\ WF_vars(TickLease(id))
        /\ WF_vars(Expire(id))
        /\ WF_vars(LiveWorkerDeliver(id))

\* Strategy liveness specification: deterministic owner progress policy (catches non-owner stalls without forced escalation masking)
Fairness == EnvWorkerFairness /\ WF_vars(OwnerFairStep)
Spec == Init /\ [][Next]_vars /\ Fairness

\* Literal KV-24 (0.1.2) liveness specification (TR-26): one WF per non-escalate stm.owner verb + stuck-only escalate fairness
OwnerDelegateAny ==
    \/ \E s \in 1..ImplSlots, cap \in CapSet, sc \in NonEmptyScopes : DelegateImplement(s, cap, sc)
    \/ \E s \in 1..ImplSlots : DelegateVerify(s)
    \/ \E s \in 1..ImplSlots : DelegateTiebreak(s)
OwnerSettleAny == \E id \in ImplIds : SettleBegin(id)
OwnerReworkAny == \E id \in ImplIds : Rework(id)
OwnerNonEscalateAny == OwnerDelegateAny \/ OwnerSettleAny \/ OwnerReworkAny \/ LandBegin
OwnerEscalateAny == (\E id \in AllIds : EscalateHandoff(id)) \/ EscalateStimulus

OwnerVerbFairness ==
    /\ WF_vars(OwnerDelegateAny)
    /\ WF_vars(OwnerSettleAny)
    /\ WF_vars(OwnerReworkAny)
    /\ WF_vars(LandBegin)

OwnerEscalateFairness ==
    IF MutDropEscalateFairness
    THEN TRUE
    ELSE WF_vars(OwnerEscalateAny /\ ~ENABLED OwnerNonEscalateAny)

SpecLiteral == Init /\ [][Next]_vars /\ EnvWorkerFairness /\ OwnerVerbFairness /\ OwnerEscalateFairness

\* Needed only for Mut06_ReleaseNoReofferCount where release does not increment reoffer_count
EpochBoundConstraint ==
    \A id \in AllIds : h[id].claim_epoch <= 5

-----------------------------------------------------------------------------
(* Safety Invariants (KV-07..KV-23, SR-07, SM-2, SM-3, TR-03, TR-10)       *)
-----------------------------------------------------------------------------

TypeOK ==
    /\ bus_mode \in {"cruise", "strict", "incident"}
    /\ draining \in BOOLEAN
    /\ stm_status \in {"unopened", "active", "settled", "escalated"}
    /\ slice_count \in 0..ImplSlots
    /\ (in_flight_merge = NULL \/ in_flight_merge.op \in {"settle", "land"})
    /\ land_waiting \in BOOLEAN
    /\ \A id \in AllIds :
        /\ h[id].status \in {"unused", "ready", "claimed", "delivered", "settled", "escalated", "dlq"}
        /\ h[id].round \in 1..MaxRounds
        /\ h[id].child_budget \in 0..2
        /\ h[id].claim_epoch \in Nat

\* KV-11: Delegated implement slices never exceed limits.max_slices_per_stimulus
KV11_SliceBudget ==
    slice_count <= MaxSlices

\* KV-21 & L14: At most one active holder per handoff, ready records always have claimed_by = NULL, no active (holder, epoch) collides with a deposed zombie, and WIP caps hold
KV21_ExclusiveHolderAndWIP ==
    /\ \A id \in AllIds :
        /\ (h[id].status = "ready") => (h[id].claimed_by = NULL)
        /\ h[id].status = "claimed" =>
            /\ h[id].claimed_by \in Families
            /\ <<h[id].claimed_by, h[id].claim_epoch>> \notin h[id].zombies
    /\ \A f \in Families : FamilyClaimedCount(f) <= FamilyMaxWIP
    /\ ActiveImplCount <= MaxWIPPerStimulus

\* KV-22 / KV-13: A deposed zombie worker NEVER mutates a handoff via deliver, renew, release, fail, or holder escalate
KV22_EpochFence ==
    \A id \in AllIds : ~h[id].zombie_mutated

\* KV-18 (SM-2, TR-04): Every settled implement handoff requiring review satisfied KV-18 for its settled round & commit
KV18_ReviewGateSafety ==
    \A id \in ImplIds :
        (h[id].status = "settled" /\ h[id].requires_verify) => StrictReviewGateSatisfied(id)

\* KV-19.1 (TR-03): Every settled implement handoff's final delivered_commit is integrated in kvasir/<stm>/integration
SettledWorkIntegrated ==
    \A id \in ImplIds :
        (h[id].status = "settled") => (h[id].delivered_commit \subseteq int_head)

\* KV-19.1 (TR-16): Every approving settled review's delivered_commit for a settled slice's round is in kvasir/<stm>/integration
ReviewWorkIntegrated ==
    \A id \in ImplIds :
        (h[id].status = "settled") => (ApprovingReviewCommits(id) \subseteq int_head)

\* KV-20 (§15.2 one-way implication): A settled stimulus satisfies integration & handoff completion conditions
KV20_SettledSoundness ==
    stm_status = "settled" =>
        /\ int_head \subseteq target_head
        /\ int_head = tested_commit
        /\ \E id \in ImplIds : h[id].status = "settled"
        /\ \A id \in AllIds : h[id].status \notin {"ready", "claimed", "delivered", "escalated"}

\* KV-19.2 (TR-17): A stimulus never settles at an integration head whose land sync/test run failed
LandedHeadNeverFailedLand ==
    (stm_status = "settled") => (int_head # failed_land_commit)

\* KV-03 / B-4 (TR-10): An active stimulus without a failed land commit or pending crash recovery preserves tested_commit == int_head
LandStaysRetryable ==
    (stm_status = "active" /\ pending_head = NULL /\ int_head # failed_land_commit) => (tested_commit = int_head)

\* KV-20 / SM-3: An escalated stimulus leaves zero live (ready, claimed, delivered) handoffs behind
SM3_NoLiveHandoffsWhenEscalated ==
    stm_status = "escalated" =>
        \A id \in AllIds : h[id].status \notin ActiveStatuses

\* KV-23 / KV-10: Active peer handoffs in stm have pairwise disjoint write scopes
KV23_WriteDisjointness ==
    \A id1, id2 \in AllIds :
        (id1 # id2
         /\ id1 # h[id2].parent_id /\ id2 # h[id1].parent_id
         /\ h[id1].status \in ActiveStatuses
         /\ h[id2].status \in ActiveStatuses)
        => (h[id1].write_scope \cap h[id2].write_scope = {})

\* SR-07: No handoff enters dlq before exhausting MaxReoffers while at least one base-eligible family exists
SR07_NoPrematureDLQ ==
    \A id \in AllIds :
        (h[id].status = "dlq" /\ BaseEligible(id) # {}) => (h[id].reoffer_count > MaxReoffers)

SafetyInvariants ==
    /\ TypeOK
    /\ KV11_SliceBudget
    /\ KV21_ExclusiveHolderAndWIP
    /\ KV22_EpochFence
    /\ KV18_ReviewGateSafety
    /\ SettledWorkIntegrated
    /\ ReviewWorkIntegrated
    /\ KV20_SettledSoundness
    /\ LandedHeadNeverFailedLand
    /\ LandStaysRetryable
    /\ SM3_NoLiveHandoffsWhenEscalated
    /\ KV23_WriteDisjointness
    /\ SR07_NoPrematureDLQ

-----------------------------------------------------------------------------
(* Temporal Action Properties (KV-07, KV-21, KV-22, KV-23)                 *)
-----------------------------------------------------------------------------

KV16_ResetLeaseAction ==
    (~draining /\ draining') =>
       \A id \in AllIds : (h[id].status = "claimed" => h'[id].lease_fresh = h[id].lease_fresh)

KV16_ResetLease == [][KV16_ResetLeaseAction]_vars

KV17_ReworkBaseAction ==
    \A id \in ImplIds :
        (h[id].status = "delivered" /\ h'[id].status = "ready" /\ h'[id].round > h[id].round) =>
            /\ h'[id].base_commit = (IF h[id].failed_settle_head = NULL THEN h[id].base_commit
                                       ELSE IF NoSettledSlice THEN target_head ELSE int_head)
            /\ h'[id].delivered_commit = h[id].delivered_commit

KV17_ReworkBase == [][KV17_ReworkBaseAction]_vars

\* KV-19.1: the first settled slice is tested on the target it will land on
KV19_SettleOnTargetAction ==
    (in_flight_merge = NULL /\ in_flight_merge' # NULL /\ NoSettledSlice) =>
        (in_flight_merge'.op = "settle" => target_head \subseteq in_flight_merge'.merged)

KV19_SettleOnTarget == [][KV19_SettleOnTargetAction]_vars

\* KV-19.2: no transition drops a commit from the target, including one pushed during a land
KV19_TargetKeepsCommits == [][target_head \subseteq target_head']_vars

\* KV-19.2: a land that skips the retest moves the target to the exact tested head, which contains the target
KV19_FastLandIsTestedAction ==
    (in_flight_merge = NULL /\ in_flight_merge' # NULL) =>
        ((in_flight_merge'.op = "land" /\ in_flight_merge'.fast_path) =>
            /\ in_flight_merge'.merged = tested_commit
            /\ target_head \subseteq tested_commit)

KV19_FastLandIsTested == [][KV19_FastLandIsTestedAction]_vars

KV21_MonotonicEpochsAction ==
    \A id \in AllIds :
        /\ h'[id].claim_epoch >= h[id].claim_epoch
        /\ (h[id].status = "ready" /\ h'[id].status = "claimed") => (h'[id].claim_epoch > h[id].claim_epoch)

KV22_ImmutableTerminalsAction ==
    /\ \A id \in AllIds :
        (h[id].status \in TerminalStatuses) => (h'[id] = h[id])
    /\ (stm_status \in {"settled", "escalated"}) => (stm_status' = stm_status)

KV07_IncidentFreezeAction ==
    (bus_mode = "incident" /\ bus_mode' = "incident" /\ last_op' # "env_recover") =>
        /\ (stm_status = "unopened" => stm_status' = "unopened")
        /\ slice_count' = slice_count
        /\ \A id \in AllIds :
            /\ ~(h[id].status = "unused" /\ h'[id].status = "ready")
            /\ ~(h[id].status = "ready" /\ h'[id].status = "claimed")
            /\ ~(h[id].status = "delivered" /\ h'[id].status = "ready")
            /\ ~(h[id].status = "delivered" /\ h'[id].status = "settled")
        /\ ~(stm_status = "active" /\ stm_status' = "settled")

OmegaDecreasesOnBusStep ==
    (last_op' \in {"bus_step", "bus_step_dup"}) =>
        LET c1_old == IF slice_count <= MaxSlices THEN MaxSlices - slice_count ELSE 0
            c1_new == IF slice_count' <= MaxSlices THEN MaxSlices - slice_count' ELSE 0
            c2_old == IF stm_status = "active" THEN 1 ELSE 0
            c2_new == IF stm_status' = "active" THEN 1 ELSE 0
            c4_old == IF int_head # failed_land_commit THEN 1 ELSE 0
            c4_new == IF int_head' # failed_land_commit' THEN 1 ELSE 0
            c5_old == FailedSettleClearCount(h, int_head)
            c5_new == FailedSettleClearCount(h', int_head')
        IN \/ c1_new < c1_old
           \/ (c1_new = c1_old /\ c2_new < c2_old)
           \/ (c1_new = c1_old /\ c2_new = c2_old /\ PsiStrictlyDecreases(h, h'))
           \/ (c1_new = c1_old /\ c2_new = c2_old
               /\ (\A id \in AllIds : (h[id].status \in ActiveStatuses <=> h'[id].status \in ActiveStatuses)
                                      /\ (h[id].status \in ActiveStatuses => TupleOf(h'[id]) = TupleOf(h[id])))
               /\ (c4_new < c4_old \/ (c4_new = c4_old /\ c5_new < c5_old)))

KV21_MonotonicEpochs == [][KV21_MonotonicEpochsAction]_vars
KV22_ImmutableTerminals == [][KV22_ImmutableTerminalsAction]_vars
KV07_IncidentFreeze == [][KV07_IncidentFreezeAction]_vars
KV23_OmegaDecreases == [][OmegaDecreasesOnBusStep]_vars

ActionProperties ==
    /\ KV21_MonotonicEpochs
    /\ KV22_ImmutableTerminals
    /\ KV07_IncidentFreeze
    /\ KV23_OmegaDecreases

-----------------------------------------------------------------------------
(* Liveness Properties (KV-24: L1 & L2)                                    *)
-----------------------------------------------------------------------------

KV24_L1_NoStrandedReady ==
    \A id \in ReachableIds : [](h[id].status = "ready" => <>(h[id].status # "ready"))

KV24_L2_StimulusConverges ==
    [](stm_status = "active" => <>(stm_status \in {"settled", "escalated"}))

=============================================================================
