--------------------------- MODULE KvasirProtocol ---------------------------
(***************************************************************************)
(* Formal TLA+ specification of the Kvasir v0.1 coordination bus kernel    *)
(* (spec/PROTOCOL-V2.md 0.2.0, KV-01..KV-25).                              *)
(*                                                                         *)
(* Models:                                                                 *)
(*  - Stimulus lifecycle: open, delegate, one-slice land (merge.lock ->     *)
(*    bus.lock guards, snapshots & commit re-checks per KV-03 & KV-19,     *)
(*    including E_0, B_0, T), pending_head crash/recovery kill points,     *)
(*    and full spec escalate (owner/human/holder)                          *)
(*  - Shared capability pool (N=2 and N=3 capabilities), WIP bulkheads,    *)
(*    tried_families rotation with wrap-around (KV-12, KV-15, SR-07)       *)
(*  - Monotonic claim_epoch fencing across all six KV-13 holder verbs      *)
(*    (deliver, renew, release, fail, ask, holder escalate), renewals bounded   *)
(*    by MaxRenewals / L_max, rework lease-field clearing (L14), and       *)
(*    explicit expire under WF(Expire)                                     *)
(*  - Review gate, by another vendor when complex (claimed -> settled on   *)
(*    deliver; settled tiebreak decides per KV-18), reproduced-over-read   *)
(*    override, optional reviews when ~requires_verify, and stale-round    *)
(*    guard (KV-18)                                                        *)
(*  - Operating modes (cruise, strict, incident halt/resume) & metastable  *)
(*    drain window (KV-07, KV-08, KV-16)                                   *)
(*  - Questions that pause a handoff until they are answered (KV-26)      *)
(*  - Vendors that change while work is under way (KV-06, KV-11)           *)
(*  - Boolean mutation toggles, each with a control that must fail          *)
(***************************************************************************)

EXTENDS Naturals, Sequences, FiniteSets, TLC

CONSTANTS
    Families,                   \* e.g., {"f1", "f2", "f3"}
    FamilyMaxWIP,               \* families.<f>.max_wip
    MaxRounds,                  \* limits.hard_max_rounds (e.g., 2)
    MaxReoffers,                \* limits.max_reoffers (e.g., 1)
    MaxQuestions,               \* limits.max_questions: questions one handoff may ask
    MaxRenewals,                \* limits.max_renewals / L_max proxy (e.g., 1)
    AllowHalt,                  \* BOOLEAN: enable halt / resume transitions
    AllowDrain,                 \* BOOLEAN: enable metastable drain window
    AllowTargetDrift,           \* BOOLEAN: enable external commit on target_branch
    AllowCrashes,               \* BOOLEAN: enable mid-commit pending_head crash
    AllowReviews,               \* BOOLEAN: enable verify / tiebreak gate
    SharedVendor,               \* Subset of Families that start with one common vendor; every other family has its own
    AllowVendorChange,          \* BOOLEAN: a landed config change moves one family to another vendor
    ReviewSmall,                \* gate.review_small: simple deliveries need a review too, by any family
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
    MutDropFailedLandGuard,     \* M09 (SM-1 / SR-23): ignore failed_land_base guard on land
    MutDropEscalationCascade,   \* M10 (SM-3 / KV-20): leave non-terminal peers active on escalate
    MutRecoverUnwritten,        \* M11 (KV-03): recovery completes a land whose ref was never written
    MutDropCommitRecheck,       \* M12, Mut24 (SR-05 / KV-19): skip bus.lock guard & CAS re-check on LandCommit
    MutSecondSlice,             \* M14 (SM-6 / KV-11, KV-23): allow a second implement handoff
    MutDropLandEpochRecheck,    \* M15 (TR-03, TR-24 / KV-19): skip h.claim_epoch == E_0 re-check on LandCommit
    MutDropLandBudgetRecheck,   \* M16 (TR-04, TR-16, TR-24 / KV-19): skip h.child_budget == B_0 re-check on LandCommit
    MutPreLockLandVerify,       \* M17 (TR-22 / KV-19): check land guards before merge.lock without re-verifying on acquire
    MutDropEscalateFairness,    \* M18 (TR-26 / KV-24): drop stuck-only owner/human escalate fairness in SpecLiteral
    MutKeepStaleBase,           \* Mut21, Mut23: keep the old base on failed-land rework and on land
    MutKeepDeadlines,           \* Mut22: rebase time but keep absolute deadlines
    MutPublishUntested,         \* Mut25: when the target moved, publish the tested merge plus the new commits
    MutPublishFailed,           \* Mut29: publish the merge although its checks failed
    MutVendorByName,            \* Mut30 (KV-11): exclude the author by name only, not its vendor
    MutVendorSnapshot,          \* Mut32 (KV-11): exclude the vendor's families by name when the review is delegated
    MutFreeQuestions,           \* Mut33 (KV-23, KV-26): asking uses up nothing
    MutIgnoreAskedReview,       \* Mut34 (KV-26): land and rework ignore a review that waits for an answer
    MutAnswerAnyQuestion,       \* Mut35 (KV-26): a late reply to an earlier question answers the open one
    MutOneReview,               \* Mut31 (KV-18): land a complex change after its first review
    NULL                        \* TLC model value

\* Fixed handoff identifier universe (one implement slot, a second only under MutSecondSlice)
ImplSlots == IF MutSecondSlice THEN 2 ELSE 1
ImplIds == {<<"I", s>> : s \in 1..ImplSlots}
VerifyIds == {<<"V", s, r>> : s \in 1..ImplSlots, r \in 1..MaxRounds}
TiebreakIds == {<<"T", s, r>> : s \in 1..ImplSlots, r \in 1..MaxRounds}
AllIds == ImplIds \cup VerifyIds \cup TiebreakIds

\* Subset of AllIds that can ever leave "unused" under the active constants
ReachableIds ==
    ImplIds
    \cup (IF AllowReviews THEN VerifyIds ELSE {})
    \cup (IF AllowReviews THEN TiebreakIds ELSE {})

HandoffKindOf(id) ==
    IF id[1] = "I" THEN "implement"
    ELSE IF id[1] = "V" THEN "verify"
    ELSE "tiebreak"

StageNum(kind) ==
    IF kind = "implement" THEN 0
    ELSE IF kind = "verify" THEN 1
    ELSE 2

PhaseNum(st) ==
    IF st = "asked" THEN 3
    ELSE IF st = "ready" THEN 2
    ELSE IF st = "claimed" THEN 1
    ELSE 0 \* "delivered"

\* Path-order-independent deterministic commit identifier for (handoff_id, round, epoch)
CommitAtom(id, r, e) ==
    IF id[1] = "I" THEN 1000 * id[2] + 100 * r + e
    ELSE IF id[1] = "V" THEN 10000 + 1000 * id[2] + 100 * r + e
    ELSE 20000 + 1000 * id[2] + 100 * r + e

\* Two capabilities on 3-family suites
CapSet == IF Cardinality(Families) >= 3 THEN {"cap2", "cap3"} ELSE {"cap2"}

InitVendor == [f \in Families |-> IF f \in SharedVendor THEN "shared" ELSE f]

\* KV-06: every ranked list holds two vendors, so a complex delivery always has a possible reviewer
RankedSet(cap) ==
    IF cap = "cap2" THEN
        IF Cardinality(Families) <= 2 THEN Families
        ELSE CHOOSE S \in SUBSET Families : Cardinality(S) = 2 /\ Cardinality({InitVendor[f] : f \in S}) = 2
    ELSE Families

VARIABLES
    bus_mode,           \* "cruise" | "strict" | "incident"
    draining,           \* BOOLEAN: bus_now_ns < bus.drain_until_ns
    target_head,        \* Set of integer commit atoms on refs/heads/<bus.target_branch>
    ext_drifted,        \* BOOLEAN: bounds external target_branch move to 1
    halt_used,          \* BOOLEAN: bounds halt episodes when CapFaultsForLiveness = TRUE
    drain_used,         \* BOOLEAN: bounds drain episodes when CapFaultsForLiveness = TRUE
    crash_used,         \* BOOLEAN: bounds SIGKILL episodes when CapFaultsForLiveness = TRUE
    stm_status,         \* "unopened" | "active" | "settled" | "escalated"
    pending_head,       \* NULL or [commit, hid]
    in_flight_merge,    \* NULL or [hid, snap_target, snap_epoch, snap_budget, merged]
    h,                  \* Function [AllIds -> HandoffRecord]
    vendor,             \* Function [Families -> vendor] from the current kvasir.toml (KV-06)
    last_op,            \* Diagnostic tag classifying bus_step vs env_* for KV-23
    land_waiting        \* BOOLEAN (Mut19 / TR-22 only): pre-verified land call waiting to acquire merge.lock

vars == <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
          stm_status, pending_head, in_flight_merge, h, vendor, last_op, land_waiting>>

-----------------------------------------------------------------------------
(* Helper Predicates & Functions                                           *)
-----------------------------------------------------------------------------

BlankHandoff(id) == [
    status             |-> "unused",
    kind               |-> HandoffKindOf(id),
    parent_id          |-> IF id[1] = "I" THEN NULL ELSE <<"I", id[2]>>,
    cap                |-> "cap2",
    exclude_families   |-> {},
    exclude_vendor     |-> NULL,
    tried_families     |-> {},
    base_commit        |-> {},
    failed_land_base   |-> NULL,
    round              |-> 1,
    child_budget       |-> IF id[1] = "I" THEN 2 ELSE 0,
    reoffer_count      |-> 0,
    claim_epoch        |-> 0,
    claimed_by         |-> NULL,
    claimed_vendor     |-> NULL,
    lease_fresh        |-> FALSE,
    holder_fault       |-> "none",
    renew_count        |-> 0,
    questions          |-> {},
    complex            |-> FALSE,
    requires_verify    |-> FALSE,
    verdict            |-> NULL,
    fidelity           |-> "none",
    delivered_commit   |-> NULL,
    zombies            |-> {},
    zombie_mutated     |-> FALSE
]

ActiveStatuses == {"ready", "claimed", "asked", "delivered"}
TerminalStatuses == {"settled", "escalated", "dlq"}

FamilyClaimedCount(f) ==
    Cardinality({id \in AllIds : h[id].status = "claimed" /\ h[id].claimed_by = f})

UsedImplCount ==
    Cardinality({id \in ImplIds : h[id].status # "unused"})

\* KV-11: exclusions by vendor follow the current configuration
BaseEligible(id) ==
    {f \in RankedSet(h[id].cap) \ h[id].exclude_families : vendor[f] # h[id].exclude_vendor}

\* KV-11 lets any family give the first review, and lets the owner exclude more. Only the suites
\* with ReviewSmall let the author's family give it. Elsewhere the owner excludes it, to save states.
FirstReviewExclusions(pid) == IF ReviewSmall THEN {} ELSE {h[pid].claimed_by}

\* KV-11: the second review of a complex delivery excludes the vendor that the author had when it
\* claimed. No other review excludes anybody. An owner can exclude more, which only removes behaviors.
SecondReviewVendor(pid) ==
    IF ~h[pid].complex \/ MutVendorByName \/ MutVendorSnapshot THEN NULL ELSE h[pid].claimed_vendor

SecondReviewNames(pid) ==
    IF ~h[pid].complex THEN {}
    ELSE IF MutVendorByName THEN {h[pid].claimed_by}
    ELSE IF MutVendorSnapshot THEN {f \in Families : vendor[f] = h[pid].claimed_vendor}
    ELSE {}

SecondReviewers(pid) ==
    {f \in RankedSet(h[pid].cap) \ SecondReviewNames(pid) : vendor[f] # SecondReviewVendor(pid)}

\* KV-12 single definition of eligibility
EligibleFamilies(id) ==
    {f \in (BaseEligible(id) \ h[id].tried_families) : FamilyClaimedCount(f) < FamilyMaxWIP}

\* Active child review for (impl_id, round) (SR-22)
HasActiveReview(impl_id, r) ==
    LET open == IF MutIgnoreAskedReview THEN {"ready", "claimed"} ELSE {"ready", "claimed", "asked"}
    IN h[<<"V", impl_id[2], r>>].status \in open \/ h[<<"T", impl_id[2], r>>].status \in open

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
           /\ ~(v_matches /\ v.verdict = "reject" /\ v.fidelity = "reproduced" /\ t.fidelity # "reproduced")
       ELSE
           /\ ~h[impl_id].complex
           /\ v_matches
           /\ v.verdict = "approve"

\* Gate check used inside Land (weakened to ignore round/base binding only under MutAllowStaleRoundReview)
ReviewGateSatisfied(impl_id) ==
    IF MutOneReview THEN
        \/ StrictReviewGateSatisfied(impl_id)
        \/ LET v == h[<<"V", impl_id[2], h[impl_id].round>>] IN v.status = "settled" /\ v.verdict = "approve"
    ELSE IF ~MutAllowStaleRoundReview THEN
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

-----------------------------------------------------------------------------
(* Potential Function Omega & Dershowitz-Manna Order (KV-23)               *)
-----------------------------------------------------------------------------

TupleOf(rec) ==
    <<MaxRounds - rec.round,
       2 - StageNum(rec.kind),
       rec.child_budget,
       MaxQuestions - Cardinality(rec.questions),
       (MaxReoffers + 1) - rec.reoffer_count,
       PhaseNum(rec.status),
       IF rec.renew_count <= MaxRenewals THEN MaxRenewals - rec.renew_count ELSE 0 >>

LexLess(a, b) ==
    \E i \in 1..Len(a) : a[i] < b[i] /\ \A j \in 1..(i - 1) : a[j] = b[j]

PsiStrictlyDecreases(h_old, h_new) ==
    LET ActOld == {id \in AllIds : h_old[id].status \in ActiveStatuses}
        ActNew == {id \in AllIds : h_new[id].status \in ActiveStatuses}
        Dropped == {id \in ActOld : id \notin ActNew \/ LexLess(TupleOf(h_new[id]), TupleOf(h_old[id]))}
    IN /\ Dropped # {}
       /\ \A id \in ActNew :
            \/ (id \in ActOld /\ TupleOf(h_new[id]) = TupleOf(h_old[id]))
            \/ (id \in Dropped)
            \/ (\E p \in Dropped : LexLess(TupleOf(h_new[id]), TupleOf(h_old[p])))

LandableCount(h_map) ==
    Cardinality({id \in ImplIds : h_map[id].status = "delivered" /\ h_map[id].failed_land_base = NULL})

BusStepTag(state_changed) ==
    IF state_changed \/ last_op # "bus_step" THEN "bus_step" ELSE "bus_step_dup"

-----------------------------------------------------------------------------
(* Crash Recovery on Entering bus.lock (KV-03, SM-4, SR-26)                *)
-----------------------------------------------------------------------------

RecoverPendingHead ==
    /\ pending_head # NULL
    /\ IF MutRecoverUnwritten \/ pending_head.commit \subseteq target_head
       THEN /\ h' = [h EXCEPT ![pending_head.hid].status = "settled", ![pending_head.hid].zombies = {}]
            /\ stm_status' = "settled"
       ELSE UNCHANGED <<h, stm_status>>
    /\ pending_head' = NULL
    /\ last_op' = "env_recover"
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   in_flight_merge, land_waiting>>

-----------------------------------------------------------------------------
(* Protocol Transitions (§4.1 & §4.2)                                      *)
-----------------------------------------------------------------------------

\* §4.2 open(stm)
OpenStimulus ==
    /\ pending_head = NULL
    /\ stm_status = "unopened"
    /\ bus_mode # "incident"
    /\ stm_status' = "active"
    /\ last_op' = "open"
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   pending_head, in_flight_merge, h, land_waiting>>

\* §4.1 delegate (implement) — KV-11, KV-12, SM-6
DelegateImplement(slot, cap) ==
    LET id == <<"I", slot>> IN
    /\ pending_head = NULL
    /\ stm_status = "active"
    /\ bus_mode # "incident"
    /\ ~draining
    /\ slot = UsedImplCount + 1
    /\ (MutSecondSlice \/ UsedImplCount = 0)
    /\ RankedSet(cap) # {}
    /\ h' = [h EXCEPT ![id] = [BlankHandoff(id) EXCEPT
                !.status       = "ready",
                !.cap          = cap,
                !.base_commit  = target_head,
                !.round        = 1,
                !.child_budget = 2]]
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, land_waiting>>

\* §4.1 delegate (verify) — KV-11, SR-09
DelegateVerify(slot) ==
    LET pid  == <<"I", slot>>
        r    == h[pid].round
        vid  == <<"V", slot, r>>
        excl == FirstReviewExclusions(pid)
    IN
    /\ AllowReviews
    /\ pending_head = NULL
    /\ stm_status = "active"
    /\ bus_mode # "incident"
    /\ ~draining
    /\ h[pid].status = "delivered"
    /\ h[pid].failed_land_base = NULL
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
                    !.round            = r,
                    !.child_budget     = 0]]
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, land_waiting>>

\* §4.1 delegate (tiebreak) — KV-11, SR-09, SR-13
DelegateTiebreak(slot) ==
    LET pid  == <<"I", slot>>
        r    == h[pid].round
        vid  == <<"V", slot, r>>
        tid  == <<"T", slot, r>>
    IN
    /\ AllowReviews
    /\ pending_head = NULL
    /\ stm_status = "active"
    /\ bus_mode # "incident"
    /\ ~draining
    /\ h[pid].status = "delivered"
    /\ h[pid].failed_land_base = NULL
    /\ h[pid].child_budget = 1
    /\ h[pid].requires_verify  \* reduction: the bus also allows a second review that gates nothing
    /\ h[vid].status = "settled"
    /\ h[vid].round = r
    /\ h[vid].base_commit = h[pid].delivered_commit
    /\ h[tid].status = "unused"
    /\ SecondReviewers(pid) # {}
    /\ h' = [h EXCEPT
                ![pid].child_budget = IF MutChildBudgetOnReview THEN 1 ELSE 0,
                ![tid] = [BlankHandoff(tid) EXCEPT
                    !.status           = "ready",
                    !.cap              = h[pid].cap,
                    !.exclude_families = SecondReviewNames(pid),
                    !.exclude_vendor   = SecondReviewVendor(pid),
                    !.base_commit      = h[pid].delivered_commit,
                    !.round            = r,
                    !.child_budget     = 0]]
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, land_waiting>>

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
                ![id].claimed_vendor = vendor[f],
                ![id].claim_epoch  = new_epoch,
                ![id].lease_fresh  = (MaxRenewals > 0 \/ MutUnboundedRenew \/ CapFaultsForLiveness),
                ![id].holder_fault = "none",
                ![id].renew_count  = 0]
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, land_waiting>>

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
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, land_waiting>>

\* §4.1 deliver (implement) by active holder — KV-07, KV-13, KV-14, KV-17 (including reflexive base_commit when is_noop)
DeliverImplement(id, gate_fires, is_noop) ==
    LET w_base == IF h[id].delivered_commit # NULL THEN h[id].delivered_commit \cup h[id].base_commit ELSE h[id].base_commit
        cmt    == IF is_noop THEN w_base ELSE w_base \cup {CommitAtom(id, h[id].round, h[id].claim_epoch)}
        cplx   == AllowReviews /\ (h[id].complex \/ gate_fires \/ (bus_mode # "cruise") \/ (h[id].round > 1))
    IN
    /\ pending_head = NULL
    /\ HandoffKindOf(id) = "implement"
    /\ h[id].status = "claimed"
    /\ h[id].holder_fault = "none"
    /\ (~is_noop \/ AllowEmptyDeliver)
    /\ h' = [h EXCEPT
                ![id].status           = "delivered",
                ![id].delivered_commit = cmt,
                ![id].complex          = cplx,
                ![id].requires_verify  = cplx \/ (AllowReviews /\ ReviewSmall),
                ![id].lease_fresh      = FALSE,
                ![id].renew_count      = 0]
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, land_waiting>>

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
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, land_waiting>>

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
               ![id].claimed_vendor = NULL,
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
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, land_waiting>>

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
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, land_waiting>>

ZombieReleaseOrFail(id, zf, ze) ==
    LET h1 == ReofferOrDLQ(id, TRUE) IN
    /\ pending_head = NULL
    /\ <<zf, ze>> \in h[id].zombies
    /\ h[id].status = "claimed"
    /\ ZombieFenceBypassed(id, zf, ze)
    /\ h' = [h1 EXCEPT ![id].zombie_mutated = TRUE]
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, land_waiting>>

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
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                       pending_head, in_flight_merge, land_waiting>>

\* §4.1 release / fail — KV-13, KV-15, SR-07
ReleaseOrFail(id, is_release) ==
    /\ pending_head = NULL
    /\ h[id].status = "claimed"
    /\ h[id].holder_fault = "none"
    /\ h' = ReofferOrDLQ(id, ~(is_release /\ MutReleaseNoReofferCount))
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, land_waiting>>

\* A question ends the claim without spending an attempt. The asker stays eligible.
AskFields(id) ==
    [h EXCEPT
        ![id].status         = "asked",
        ![id].questions      = IF MutFreeQuestions THEN @ ELSE @ \cup {h[id].claim_epoch},
        ![id].claimed_by     = NULL,
        ![id].claimed_vendor = NULL,
        ![id].lease_fresh    = FALSE,
        ![id].holder_fault   = "none",
        ![id].renew_count    = 0,
        ![id].zombies        = @ \cup {<<h[id].claimed_by, h[id].claim_epoch>>}]

\* §4.1 ask by active holder — KV-13, KV-26
Ask(id) ==
    /\ pending_head = NULL
    /\ h[id].status = "claimed"
    /\ h[id].holder_fault = "none"
    /\ Cardinality(h[id].questions) < MaxQuestions
    /\ h' = AskFields(id)
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, land_waiting>>

ZombieAsk(id, zf, ze) ==
    /\ pending_head = NULL
    /\ <<zf, ze>> \in h[id].zombies
    /\ h[id].status = "claimed"
    /\ Cardinality(h[id].questions) < MaxQuestions
    /\ ZombieFenceBypassed(id, zf, ze)
    /\ h' = [AskFields(id) EXCEPT ![id].zombie_mutated = TRUE]
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, land_waiting>>

\* §4.1 answer by stm.owner or human, in any mode — KV-26. A reply can arrive late, so e is
\* the epoch of any question asked so far. Only a reply to the open question is accepted.
Answer(id, e) ==
    /\ pending_head = NULL
    /\ h[id].status = "asked"
    /\ MutAnswerAnyQuestion \/ e = h[id].claim_epoch
    /\ h' = [h EXCEPT ![id].status = "ready",
                     ![id].zombie_mutated = @ \/ e # h[id].claim_epoch]
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, land_waiting>>

\* §4.1 expire — KV-14, KV-15, SR-06
Expire(id) ==
    /\ ~MutDisableExpire
    /\ pending_head = NULL
    /\ h[id].status = "claimed"
    /\ ~h[id].lease_fresh
    /\ h' = ReofferOrDLQ(id, TRUE)
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, land_waiting>>

-----------------------------------------------------------------------------
(* Two-Phase Land Under merge.lock -> bus.lock (KV-03, KV-19)              *)
-----------------------------------------------------------------------------

\* KV-19.1 guards
LandGuards(id) ==
    /\ id \in ImplIds
    /\ stm_status = "active"
    /\ bus_mode # "incident"
    /\ h[id].status = "delivered"
    /\ (MutAllowStaleRoundReview \/ ~HasActiveReview(id, h[id].round))
    /\ (MutDropFailedLandGuard \/ h[id].failed_land_base = NULL)
    /\ (~h[id].requires_verify \/ ReviewGateSatisfied(id))

\* KV-19.1 & KV-19.2: merge.lock is held, bus.lock is not. Snapshot E_0, B_0 and T, merge onto T.
StartMerge(id) ==
    /\ pending_head = NULL
    /\ in_flight_merge = NULL
    /\ in_flight_merge' = [
           hid         |-> id,
           snap_target |-> target_head,
           snap_epoch  |-> h[id].claim_epoch,
           snap_budget |-> h[id].child_budget,
           merged      |-> (IF MutKeepStaleBase THEN h[id].base_commit ELSE target_head)
                               \cup h[id].delivered_commit \cup ApprovingReviewCommits(id)]
    /\ last_op' = "env_merge_begin"
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, h>>

LandBegin(id) ==
    /\ ~MutPreLockLandVerify
    /\ LandGuards(id)
    /\ StartMerge(id)
    /\ UNCHANGED land_waiting

\* Mut19 (TR-22): verify the guards under bus.lock BEFORE waiting for merge.lock
LandVerifyPreLock(id) ==
    /\ MutPreLockLandVerify
    /\ ~land_waiting
    /\ pending_head = NULL
    /\ LandGuards(id)
    /\ land_waiting' = TRUE
    /\ last_op' = "env_merge_begin"
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, h>>

\* Mut19 (TR-22): acquire merge.lock later and snapshot without verifying the guards again
LandBeginPreLock(id) ==
    /\ MutPreLockLandVerify
    /\ land_waiting
    /\ id \in ImplIds
    /\ h[id].status = "delivered"
    /\ StartMerge(id)
    /\ land_waiting' = FALSE

\* KV-19.3 bus.lock re-check (M15 drops the E_0 check, M16 drops the B_0 check)
LandRecheckHolds ==
    LET id == in_flight_merge.hid IN
    /\ bus_mode # "incident"
    /\ stm_status = "active"
    /\ h[id].status = "delivered"
    /\ (MutDropLandEpochRecheck \/ h[id].claim_epoch = in_flight_merge.snap_epoch)
    /\ (MutDropLandBudgetRecheck \/ h[id].child_budget = in_flight_merge.snap_budget)
    /\ (MutAllowStaleRoundReview \/ ~HasActiveReview(id, h[id].round))
    /\ (MutPublishUntested \/ target_head = in_flight_merge.snap_target)

\* KV-19.3: acquire bus.lock, re-check, then publish, crash around the ref update or record the failure
LandCommit(tests_pass, crash_phase) ==
    LET id     == in_flight_merge.hid
        commit == IF MutPublishUntested THEN in_flight_merge.merged \cup target_head ELSE in_flight_merge.merged
    IN
    /\ pending_head = NULL
    /\ in_flight_merge # NULL
    /\ (MutDropCommitRecheck \/ LandRecheckHolds)
    /\ in_flight_merge' = NULL
    /\ target_head' = IF (tests_pass \/ MutPublishFailed) /\ crash_phase # "before_ref" THEN commit ELSE target_head
    /\ IF crash_phase = "none" THEN
           /\ stm_status' = IF tests_pass THEN "settled" ELSE stm_status
           /\ h' = IF tests_pass
                   THEN [h EXCEPT ![id].status = "settled", ![id].zombies = {}]
                   ELSE [h EXCEPT ![id].failed_land_base = in_flight_merge.snap_target]
           /\ UNCHANGED <<pending_head, crash_used>>
           /\ last_op' = "bus_step"
       ELSE \* "before_ref" | "after_ref"
           /\ tests_pass
           /\ AllowCrashes /\ (~CapFaultsForLiveness \/ ~crash_used)
           /\ UNCHANGED <<stm_status, h>>
           /\ pending_head' = [commit |-> commit, hid |-> id]
           /\ crash_used' = CapFaultsForLiveness
           /\ last_op' = "env_crash"
    /\ UNCHANGED <<vendor, bus_mode, draining, ext_drifted, halt_used, drain_used, land_waiting>>

\* KV-19 refusal on bus.lock re-check mismatch: zero .kvasir/ state, git ref, or seq mutation
MergeRefuse ==
    /\ pending_head = NULL
    /\ in_flight_merge # NULL
    /\ ~MutDropCommitRecheck
    /\ ~LandRecheckHolds
    /\ in_flight_merge' = NULL
    /\ last_op' = "env_merge_refuse"
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, h, land_waiting>>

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
                ![id].base_commit        = IF h[id].failed_land_base # NULL /\ ~MutKeepStaleBase
                                            THEN target_head ELSE @,
                ![id].failed_land_base   = NULL,
                ![id].claimed_by         = NULL,
                ![id].claimed_vendor     = NULL,
                ![id].lease_fresh        = FALSE,
                ![id].holder_fault       = "none",
                ![id].reoffer_count      = 0,
                ![id].tried_families     = {},
                ![id].zombies            = @ \cup {<<h[id].claimed_by, h[id].claim_epoch>>}]
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, land_waiting>>

\* §4.1 escalate (handoff, by stm.owner or human) — KV-20, TR-06
EscalateHandoff(id) ==
    /\ pending_head = NULL
    /\ stm_status = "active"
    /\ h[id].status \in ActiveStatuses
    /\ stm_status' = "escalated"
    /\ h' = CascadeEscalateHandoffs(id)
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                       pending_head, in_flight_merge, land_waiting>>

\* §4.1 escalate (handoff, by current live claimed_by holder) — KV-13, KV-20, TR-06
EscalateByHolder(id) ==
    /\ pending_head = NULL
    /\ stm_status = "active"
    /\ h[id].status = "claimed"
    /\ h[id].holder_fault = "none"
    /\ stm_status' = "escalated"
    /\ h' = CascadeEscalateHandoffs(id)
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                       pending_head, in_flight_merge, land_waiting>>

\* §4.2 escalate (stimulus-level, by stm.owner or human) — KV-20, SR-24, TR-06
EscalateStimulus ==
    /\ pending_head = NULL
    /\ stm_status = "active"
    /\ stm_status' = "escalated"
    /\ h' = CascadeEscalateHandoffs(NULL)
    /\ last_op' = "bus_step"
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                       pending_head, in_flight_merge, land_waiting>>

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
    /\ UNCHANGED <<vendor, draining, target_head, ext_drifted, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, h, land_waiting>>

Resume(new_mode) ==
    /\ pending_head = NULL
    /\ bus_mode = "incident"
    /\ new_mode \in {"cruise", "strict"}
    /\ bus_mode' = new_mode
    /\ last_op' = "env_resume"
    /\ UNCHANGED <<vendor, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, h, land_waiting>>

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
    /\ UNCHANGED <<vendor, bus_mode, target_head, ext_drifted, halt_used, crash_used,
                   stm_status, pending_head, in_flight_merge, land_waiting>>

DrainExpire ==
    /\ pending_head = NULL
    /\ draining
    /\ draining' = FALSE
    /\ last_op' = "env_drain_end"
    /\ UNCHANGED <<vendor, bus_mode, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, h, land_waiting>>

TickLease(id) ==
    /\ pending_head = NULL
    /\ h[id].status = "claimed"
    /\ h[id].lease_fresh
    /\ h' = [h EXCEPT ![id].lease_fresh = FALSE]
    /\ last_op' = "env_tick"
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, land_waiting>>

InjectWorkerFault(id, fault) ==
    /\ CapFaultsForLiveness
    /\ pending_head = NULL
    /\ h[id].status = "claimed"
    /\ h[id].holder_fault = "none"
    /\ (fault = "crashed" \/ (fault = "renew_loop" /\ (MaxRenewals > 0 \/ MutUnboundedRenew)))
    /\ h' = [h EXCEPT ![id].holder_fault = fault]
    /\ last_op' = "env_fault"
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, land_waiting>>

ExternalTargetAdvance ==
    /\ AllowTargetDrift
    /\ ~ext_drifted
    /\ stm_status = "active"
    /\ target_head' = target_head \cup {1}
    /\ ext_drifted' = TRUE
    /\ last_op' = "env_ext"
    /\ UNCHANGED <<vendor, bus_mode, draining, halt_used, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, h, land_waiting>>

\* KV-06: a landed kvasir.toml moves one family into or out of the shared vendor. It has to stay
\* valid, so every ranked list keeps two vendors. Bounded to one change.
ChangeVendor(f) ==
    /\ AllowVendorChange
    /\ vendor = InitVendor
    /\ stm_status = "active"
    /\ vendor' = [vendor EXCEPT ![f] = IF @ = "shared" THEN f ELSE "shared"]
    /\ \A cap \in CapSet : Cardinality({vendor'[g] : g \in RankedSet(cap)}) >= 2
    /\ last_op' = "env_vendor"
    /\ UNCHANGED <<bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, h, land_waiting>>

Terminated ==
    /\ pending_head = NULL
    /\ in_flight_merge = NULL
    /\ stm_status \in {"settled", "escalated"}
    /\ last_op' = "terminated"
    /\ UNCHANGED <<vendor, bus_mode, draining, target_head, ext_drifted, halt_used, drain_used, crash_used,
                   stm_status, pending_head, in_flight_merge, h, land_waiting>>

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
    /\ pending_head = NULL
    /\ in_flight_merge = NULL
    /\ h = [id \in AllIds |-> BlankHandoff(id)]
    /\ vendor = InitVendor
    /\ last_op = "init"
    /\ land_waiting = FALSE

\* Named per-verb zombie action wrappers so TLC prints exact action labels on traces (TR-28 remainder)
ZombieDeliverAny(id) == \E z \in h[id].zombies : ZombieDeliver(id, z[1], z[2])
ZombieRenewAny(id) == \E z \in h[id].zombies : ZombieRenew(id, z[1], z[2])
ZombieReleaseOrFailAny(id) == \E z \in h[id].zombies : ZombieReleaseOrFail(id, z[1], z[2])
AnswerAny == \E id \in AllIds : \E e \in h[id].questions : Answer(id, e)
ZombieAskAny(id) == \E z \in h[id].zombies : ZombieAsk(id, z[1], z[2])
ZombieEscalateAny(id) == \E z \in h[id].zombies : ZombieEscalate(id, z[1], z[2])

Next ==
    \/ RecoverPendingHead
    \/ OpenStimulus
    \/ \E s \in 1..ImplSlots, cap \in CapSet : DelegateImplement(s, cap)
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
    \/ \E id \in AllIds : ZombieAskAny(id)
    \/ \E id \in AllIds : ZombieEscalateAny(id)
    \/ \E id \in AllIds, ir \in (IF MutReleaseNoReofferCount THEN BOOLEAN ELSE {TRUE}) : ReleaseOrFail(id, ir)
    \/ \E id \in AllIds : Expire(id)
    \/ \E id \in AllIds : Ask(id)
    \/ AnswerAny
    \/ \E id \in ImplIds : LandBegin(id) \/ LandVerifyPreLock(id) \/ LandBeginPreLock(id)
    \/ \E tp \in BOOLEAN, cp \in {"none", "before_ref", "after_ref"} : LandCommit(tp, cp)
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
    \/ \E f \in Families : ChangeVendor(f)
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
        \/ SecondReviewers(id) = {})

\* TR-07: In Fairness, escalate applies only when no non-escalate owner progress verb is enabled
EscalateHandoffStuck(id) ==
    /\ in_flight_merge = NULL
    /\ bus_mode # "incident"
    /\ id \in ImplIds
    /\ h[id].status = "delivered"
    /\ ~HasActiveReview(id, h[id].round)
    /\ h[id].round = MaxRounds
    /\ (h[id].failed_land_base # NULL \/ ReviewStuck(id))
    /\ EscalateHandoff(id)

EscalateStimulusStuck ==
    /\ in_flight_merge = NULL
    /\ bus_mode # "incident"
    /\ \A id \in AllIds : h[id].status \notin ActiveStatuses
    /\ UsedImplCount > 0
    /\ EscalateStimulus

OwnerFairStep ==
    \/ DelegateImplement(1, DefaultCap)
    \/ \E s \in 1..ImplSlots :
        /\ h[<<"I", s>>].requires_verify
        /\ ~ReviewGateSatisfied(<<"I", s>>)
        /\ DelegateVerify(s)
    \/ \E s \in 1..ImplSlots :
        /\ h[<<"I", s>>].requires_verify
        /\ ~ReviewGateSatisfied(<<"I", s>>)
        /\ DelegateTiebreak(s)
    \/ \E id \in ImplIds : LandBegin(id)
    \/ \E id \in ImplIds :
        /\ (h[id].failed_land_base # NULL \/ ReviewStuck(id))
        /\ Rework(id)
    \/ AnswerAny
    \/ \E id \in ImplIds : EscalateHandoffStuck(id)
    \/ EscalateStimulusStuck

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
    /\ WF_vars(LandCommit(TRUE, "none"))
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
    \/ \E s \in 1..ImplSlots, cap \in CapSet : DelegateImplement(s, cap)
    \/ \E s \in 1..ImplSlots : DelegateVerify(s)
    \/ \E s \in 1..ImplSlots : DelegateTiebreak(s)
OwnerLandAny == \E id \in ImplIds : LandBegin(id)
OwnerReworkAny == \E id \in ImplIds : Rework(id)
OwnerAnswerAny == AnswerAny
OwnerNonEscalateAny == OwnerDelegateAny \/ OwnerLandAny \/ OwnerReworkAny \/ OwnerAnswerAny
OwnerEscalateAny == (\E id \in AllIds : EscalateHandoff(id)) \/ EscalateStimulus

OwnerVerbFairness ==
    /\ WF_vars(OwnerDelegateAny)
    /\ WF_vars(OwnerLandAny)
    /\ WF_vars(OwnerReworkAny)
    /\ WF_vars(OwnerAnswerAny)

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
    /\ land_waiting \in BOOLEAN
    /\ \A id \in AllIds :
        /\ h[id].status \in {"unused", "ready", "claimed", "asked", "delivered", "settled", "escalated", "dlq"}
        /\ h[id].round \in 1..MaxRounds
        /\ h[id].child_budget \in 0..2
        /\ h[id].questions \subseteq 0..h[id].claim_epoch
        /\ Cardinality(h[id].questions) <= MaxQuestions
        /\ h[id].claim_epoch \in Nat

\* KV-11 & KV-23: A stimulus has at most one implement handoff
KV23_SingleSlice ==
    UsedImplCount <= 1

\* KV-21 & L14: At most one active holder per handoff, ready records always have claimed_by = NULL, no active (holder, epoch) collides with a deposed zombie, and WIP caps hold
KV21_ExclusiveHolderAndWIP ==
    /\ \A id \in AllIds :
        /\ (h[id].status \in {"ready", "asked"}) => (h[id].claimed_by = NULL)
        /\ h[id].status = "claimed" =>
            /\ h[id].claimed_by \in Families
            /\ <<h[id].claimed_by, h[id].claim_epoch>> \notin h[id].zombies
    /\ \A f \in Families : FamilyClaimedCount(f) <= FamilyMaxWIP

\* KV-22 / KV-13 / KV-26: A deposed zombie worker NEVER mutates a handoff via deliver, renew, release, fail, ask or holder escalate,
\* and neither does a late reply to an earlier question
KV22_EpochFence ==
    \A id \in AllIds : ~h[id].zombie_mutated

\* KV-18 (SM-2, TR-04): Every settled implement handoff requiring review satisfied KV-18 for its settled round & commit
KV18_ReviewGateSafety ==
    \A id \in ImplIds :
        (h[id].status = "settled" /\ h[id].requires_verify) => StrictReviewGateSatisfied(id)

\* KV-11: the second review of a complex delivery never comes from the author's vendor
KV11_OtherVendorReviews ==
    \A id \in ImplIds :
        LET t == h[<<"T", id[2], h[id].round>>]
        IN (h[id].status \in {"delivered", "settled"} /\ h[id].complex /\ t.claimed_by # NULL) =>
               t.claimed_vendor # h[id].claimed_vendor

\* KV-19 (TR-03): Every settled implement handoff's final delivered_commit is on the target
SettledWorkIntegrated ==
    \A id \in ImplIds :
        (h[id].status = "settled") => (h[id].delivered_commit \subseteq target_head)

\* KV-19 (TR-16): Every approving settled review's delivered_commit for a settled slice's round is on the target
ReviewWorkIntegrated ==
    \A id \in ImplIds :
        (h[id].status = "settled") => (ApprovingReviewCommits(id) \subseteq target_head)

\* KV-20: The stimulus settles together with its implement handoff and leaves nothing unfinished
KV20_SettledSoundness ==
    /\ (stm_status = "settled") <=> (\E id \in ImplIds : h[id].status = "settled")
    /\ stm_status = "settled" => \A id \in AllIds : h[id].status \notin (ActiveStatuses \cup {"escalated"})

\* KV-20 / SM-3: An escalated stimulus leaves zero live (ready, claimed, delivered) handoffs behind
SM3_NoLiveHandoffsWhenEscalated ==
    stm_status = "escalated" =>
        \A id \in AllIds : h[id].status \notin ActiveStatuses

\* SR-07: No handoff enters dlq before exhausting MaxReoffers while at least one base-eligible family exists.
\* A vendor change after the fact can add such a family, so this holds for unchanged vendors only.
SR07_NoPrematureDLQ ==
    \A id \in AllIds :
        (h[id].status = "dlq" /\ vendor = InitVendor /\ BaseEligible(id) # {}) => (h[id].reoffer_count > MaxReoffers)

SafetyInvariants ==
    /\ TypeOK
    /\ KV23_SingleSlice
    /\ KV21_ExclusiveHolderAndWIP
    /\ KV22_EpochFence
    /\ KV18_ReviewGateSafety
    /\ KV11_OtherVendorReviews
    /\ SettledWorkIntegrated
    /\ ReviewWorkIntegrated
    /\ KV20_SettledSoundness
    /\ SM3_NoLiveHandoffsWhenEscalated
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
            /\ h'[id].base_commit = (IF h[id].failed_land_base = NULL THEN h[id].base_commit ELSE target_head)
            /\ h'[id].delivered_commit = h[id].delivered_commit

KV17_ReworkBase == [][KV17_ReworkBaseAction]_vars

\* KV-19.2: a land is tested on the target it will publish to
KV19_LandOnTarget ==
    [][(in_flight_merge = NULL /\ in_flight_merge' # NULL) => target_head \subseteq in_flight_merge'.merged]_vars

\* KV-19.3: no transition drops a commit from the target, including one pushed during a land
KV19_TargetKeepsCommits == [][target_head \subseteq target_head']_vars

\* KV-19.3: apart from outside pushes, the target only moves to the exact commit that was tested,
\* and only if it passed (the stimulus settles, or a crash leaves that to recovery)
KV19_LandedIsTested ==
    [][(target_head' # target_head /\ last_op' # "env_ext") =>
           /\ in_flight_merge # NULL
           /\ target_head' = in_flight_merge.merged
           /\ stm_status' = "settled" \/ pending_head' # NULL]_vars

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
        /\ \A id \in AllIds :
            /\ ~(h[id].status = "unused" /\ h'[id].status = "ready")
            /\ ~(h[id].status = "ready" /\ h'[id].status = "claimed")
            /\ ~(h[id].status = "delivered" /\ h'[id].status = "ready")
            /\ ~(h[id].status = "delivered" /\ h'[id].status = "settled")
        /\ ~(stm_status = "active" /\ stm_status' = "settled")

OmegaDecreasesOnBusStep ==
    (last_op' \in {"bus_step", "bus_step_dup"}) =>
        LET c1_old == IF UsedImplCount = 0 THEN 1 ELSE 0
            c1_new == IF UsedImplCount' = 0 THEN 1 ELSE 0
            c2_old == IF stm_status = "active" THEN 1 ELSE 0
            c2_new == IF stm_status' = "active" THEN 1 ELSE 0
        IN \/ c1_new < c1_old
           \/ (c1_new = c1_old /\ c2_new < c2_old)
           \/ (c1_new = c1_old /\ c2_new = c2_old /\ PsiStrictlyDecreases(h, h'))
           \/ (c1_new = c1_old /\ c2_new = c2_old
               /\ (\A id \in AllIds : (h[id].status \in ActiveStatuses <=> h'[id].status \in ActiveStatuses)
                                      /\ (h[id].status \in ActiveStatuses => TupleOf(h'[id]) = TupleOf(h[id])))
               /\ LandableCount(h') < LandableCount(h))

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
