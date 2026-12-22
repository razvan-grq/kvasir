---
name: verify-kvasir-protocol
description: >-
  Model-check Kvasir Protocol 0.1.3's lease, claim_epoch fencing, cross-family
  review gate, two-phase merge.lock -> bus.lock settle/land (guard verification
  after merge.lock plus E_0, B_0, H_0, I, T commit re-checks), pending_head
  crash recovery, Dershowitz-Manna termination (Omega), and L1/L2 liveness
  (under both strategy OwnerFairStep and literal KV-24 fairness) with TLC across
  12 baseline suites (17 runs) and 25 single-guard failing-mutation controls.
  A second, small model covers several stimuli in parallel (3 suites, 3 controls).
  Run whenever editing spec/PROTOCOL-V2.md, spec/tla/, or internal/bus/.
license: MIT
---

# Verify the Kvasir Protocol Kernel (`spec/tla/`)

`spec/tla/KvasirProtocol.tla` formally models the single-stimulus coordination state machines, lock ordering (`merge.lock` → `bus.lock`), and fencing guards in [`spec/PROTOCOL-V2.md`](../../../spec/PROTOCOL-V2.md) (`0.1.3`, `KV-01`..`KV-25`) using TLC across twelve bounded baseline `.cfg` suites in `spec/tla/baselines/` (`7` safety + `5` liveness checked under **both** strategy `Spec` and literal `KV-24` `SpecLiteral`, `17` passing runs total) and twenty-five single-guard mandatory failing-mutation controls in `spec/tla/mutations/`.

`spec/tla/KvasirParallel.tla` models what several stimuli share: the target branch, `merge.lock` and the worker cap. It has three suites and three controls, named `Parallel*`, and takes a few seconds. It leaves out leases, reviews, crashes, halts and priorities, which the first model covers for one stimulus.

## Promises Guarded (in Plain Words)

- **`KV21_ExclusiveHolderAndWIP` & `KV21_MonotonicEpochs` (`KV-12`, `KV-13`, `KV-21`, `L14`):** At most one worker holds a live lease per handoff, every `ready` record has `claimed_by == null` (including after `rework`), `claim_epoch` strictly increases on every `claim` (never resetting on `rework`), and per-family / per-stimulus WIP caps are never exceeded.
- **`KV22_EpochFence` & `KV22_ImmutableTerminals` (`KV-13`, `KV-22`):** A deposed ("zombie") worker from an expired, released, failed, or reworked claim can never mutate a handoff via `deliver`, `renew`, `release`, `fail`, or holder `escalate`—even if the same family re-claims the task (ABA). Terminal statuses (`{settled, escalated, dlq}` on handoffs, `{settled, escalated}` on stimuli) are strictly immutable.
- **`KV18_ReviewGateSafety`, `SettledWorkIntegrated` & `ReviewWorkIntegrated` (`KV-18`, `KV-19.1`, `SM-2`, `TR-03`, `TR-04`, `TR-16`, `TR-18`, `TR-24`):** Every settled slice requiring cross-family verification was approved on its *final* `(round, delivered_commit)` (with `settled` `tiebreak` governing over `verify`, falling back to `verify` if `tiebreak` entered `dlq`, `reproduced` rejections overriding `read`-only tiebreak approvals, and settled optional reviews not gating `settle` when `requires_verify == false`), and both its final `delivered_commit` and every approving settled review's `delivered_commit` for that round are contained in `kvasir/<stm>/integration`.
- **`KV20_SettledSoundness`, `LandedHeadNeverFailedLand`, `LandStaysRetryable` & `SM3_NoLiveHandoffsWhenEscalated` (`KV-03`, `KV-19.2`, `KV-20`, `SM-3`, `B-4`, `TR-10`, `TR-17`, `TR-22`):** Both `settle` and `land` acquire `merge.lock` *before* verifying guards and snapshotting `(E_0, B_0, H_0)` or `(I, T)` under `bus.lock`; a stimulus settles solely via `land` after `target_branch` contains its tested integration head with zero active or escalated handoffs, never settles at an integration head whose `land` sync/test run failed (neither via queued pre-lock `land` retries nor empty fix slices), preserves `tested_commit == head(integration)` across crashes while active, and atomically terminates all active handoffs on escalation.
- **`KV19_TargetKeepsCommits` & `KV19_FastLandIsTested` (`KV-19.2`):** The target branch never loses a commit, including one pushed while a `land` runs. A `land` that skips the retest moves the target to the exact tested head, which already contains the target.
- **`KV11_SliceBudget`, `KV23_WriteDisjointness` & `KV23_OmegaDecreases` (`KV-10`, `KV-11`, `KV-23`, `SM-1`, `SM-6`):** Delegated `implement` slices never exceed `limits.max_slices_per_stimulus`, concurrent active peers never hold overlapping write scopes, and every post-`open` protocol step under `bus.lock` strictly decreases the well-founded lexicographic / Dershowitz–Manna potential `Ω(stm)`.
- **`CombinationTested`, `NoRetest` & `EveryStimulusEnds` (parallel model, `KV-12`, `KV-19`):** Whatever is on the target passed the checks as one combination, not only stimulus by stimulus. Every stimulus lands or escalates. If landings go before settles and nobody pushes from outside, no landing needs a retest. The watcher wakes owners in that order, but the protocol does not require it. In any order, all but one landing can need a retest.
- **`SR07_NoPrematureDLQ` (`KV-15`, `SR-07`):** `tried_families` wraps when all base-eligible families have been tried within `max_reoffers`, so a transient timeout in a 2-family `verify` never prematurely quarantines the handoff to `dlq`.
- **`KV07_IncidentFreeze` (`KV-07`, `KV-08`, `SR-05`):** While `bus.mode == "incident"`, no new stimulus, delegation, claim, rework, settlement commit, or landing commit occurs—even for a `settle` or `land` that began under `merge.lock` before `halt`.
- **`KV24_L1_NoStrandedReady` & `KV24_L2_StimulusConverges` (`KV-24`, `TR-07`, `TR-08`, `TR-12`, `TR-26`):** Verified across all 5 liveness configs under **both** complementary fairness specifications:
  1. **`Spec` (`WF_vars(OwnerFairStep)` strategy fairness):** Forces owner escalation *only* in the two terminal stuck shapes (`EscalateHandoffStuck`, `EscalateStimulusStuck`), catching any non-owner stall where forced escalation could otherwise mask a wedged handoff.
  2. **`SpecLiteral` (`KV-24` `0.1.3` literal fairness):** One `WF_vars` per non-`escalate` `stm.owner` verb (`delegate`, `settle`, `rework`, `land`) plus `WF_vars(OwnerEscalateAny /\ ~ENABLED OwnerNonEscalateAny)` (with `Mut20` proving that dropping the stuck-only `escalate` fairness clause violates **L2**).

## Run It

```bash
bash spec/tla/verify.sh            # SHA-256 sync, SANY, 7 safety, 3 parallel, 5 Spec, 5 SpecLiteral, 28 controls and 28 toggle-offs
bash spec/tla/verify.sh --quick    # Skips MultiSliceReviews and liveness. Runs 6 safety, 3 parallel, 28 controls and 28 toggle-offs.
TLC_TIMEOUT_SEC=1200 bash spec/tla/verify.sh  # Override default 900s per-check timeout guard
```

- **Exit 0:** `spec/PROTOCOL-V2.md` (`0.1.3`) SHA-256 matches, SANY passed, all 20 baseline runs explored 100% of their state spaces (`0 states left on queue`), and all 28 mutation configs exited `12` or `13` on their exact violation lines (`-workers 1 -fp 1`, `TR-27`) while passing when toggled off.
- **Exit 1:** `PROTOCOL-V2.md` drifted, a baseline property broke, a check timed out, OR a mutation exited with a non-violation TLC code (e.g. `11` deadlock, `75` eval error, `150`/`151` SANY error, `255` runtime exception) or missed its exact violation line.
- **Exit 2:** Java 11+, `python3`, or `spec/tla/lib/tla2tools.jar` is missing (run `bash spec/tla/setup.sh`).

## Per-Config Coverage & Stated Model Limits (`TR-05`, `TR-15`, `TR-18`..`TR-28`)

### Baseline Suites (`spec/tla/baselines/`, `17/17` runs PASS against `PROTOCOL-V2.md` `0.1.3`)

*(Verified on 2026-12-23. Each `KvasirLiveness*.cfg` runs twice: under `Spec` and under `SpecLiteral`, exploring identical reachable state graphs.)*

| Config (`spec/tla/baselines/`) | Mode | Families / Slices / Rounds | Reoffers / Renewals | Reviews / EmptyDeliv / Halt / Drain / Drift / Crash | Distinct States (Depth) |
|---|---|---|---|---|---|
| `KvasirSafetyRebase.cfg` | Safety + `Ω` | `2` / `2` / `2` | `0` / `0` | `OFF` / `OFF` / `OFF` / `ON` (unb.) / `OFF` / `OFF` | `67,785` (`24`) |
| `KvasirSafety.cfg` | Safety + `Ω` | `3` (`cap2`+`cap3`) / `1` / `1` | `1` / `1` | `ON` / `OFF` / `ON` (unb.) / `ON` (unb.) / `ON` / `ON` (unb.) | `2,164,693` (`27`) |
| `KvasirSafetyRework.cfg` | Safety + `Ω` | `3` (`cap2`+`cap3`) / `1` / `2` | `0` / `0` | `ON` / `OFF` / `OFF` / `OFF` / `ON` / `ON` (unb.) | `916,982` (`28`) |
| `KvasirSafetyReworkHalt.cfg` | Safety + `Ω` | `3` (`cap2`+`cap3`) / `1` / `2` | `0` / `0` | `ON` / `OFF` / `ON` (unb.) / `OFF` / `OFF` / `OFF` | `1,124,611` (`27`) |
| `KvasirSafetyTwoFamilyWrap.cfg` | Safety + `Ω` | `2` (`cap2`) / `1` / `2` | `1` / `1` | `ON` / `ON` / `OFF` / `ON` (unb.) / `ON` / `ON` (unb.) | `1,354,154` (`33`) |
| `KvasirSafetyMultiSlice.cfg` | Safety + `Ω` | `2` (`cap2`) / `2` / `1` | `1` / `0` | `OFF` / `ON` / `OFF` / `OFF` / `ON` / `ON` (unb.) | `150,272` (`22`) |
| `KvasirSafetyMultiSliceReviews.cfg` | Safety + `Ω` | `3` (`cap3`) / `2` / `1` | `0` / `0` | `ON` / `OFF` / `OFF` / `OFF` / `OFF` / `OFF` | `13,599,331` (`29`) |
| `KvasirLiveness.cfg` | `Spec` + `SpecLiteral` | `2` (`cap2`) / `1` / `1` | `1` / `1` | `ON` / `OFF` / `ON` (1 ep.) / `ON` (1 ep.) / `ON` / `ON` (1 ep.) | `260,985` (`26`) |
| `KvasirLivenessRework.cfg` | `Spec` + `SpecLiteral` | `2` (`cap2`) / `1` / `2` | `0` / `0` | `ON` / `OFF` / `ON` (1 ep.) / `OFF` / `ON` / `OFF` | `59,571` (`24`) |
| `KvasirLivenessTiebreak.cfg` | `Spec` + `SpecLiteral` | `3` (`cap2`+`cap3`) / `1` / `1` | `0` / `0` | `ON` / `OFF` / `OFF` / `OFF` / `OFF` / `ON` (1 ep.) | `11,688` (`19`) |
| `KvasirLivenessMultiSlice.cfg` | `Spec` + `SpecLiteral` | `2` (`cap2`) / `2` / `1` | `0` / `0` | `ON` / `OFF` / `OFF` / `OFF` / `OFF` / `OFF` | `169,979` (`23`) |
| `KvasirLivenessRedLandCrash.cfg` | `Spec` + `SpecLiteral` | `2` (`cap2`) / `2` / `1` | `0` / `0` | `OFF` / `ON` / `OFF` / `OFF` / `ON` / `ON` (1 ep., `land_red`) | `7,624` (`19`) |

| Parallel config (`spec/tla/baselines/`) | Stimuli / Workers / Rounds | Outside pushes | Checks | Distinct States |
|---|---|---|---|---|
| `ParallelAnyOrder.cfg` | `3` / `2` / `2` | `1` | Safety, settle and land in any order | `122,895` |
| `ParallelLandFirst.cfg` | `4` / `2` / `2` | `0` | Safety and `NoRetest`, landings first | `39,984` |
| `ParallelProgress.cfg` | `3` / `1` / `1` | `0` | Safety and `EveryStimulusEnds` | `905` |

### Mandatory Single-Guard Failing-Mutation Controls (`spec/tla/mutations/`, `-workers 1 -fp 1`)

| Config | Constant Enabled | Single Guard Dropped / Bug Restored | Property Verified to Fail (`-workers 1 -fp 1`) |
|---|---|---|---|
| `Mut01_DropDeliverEpochCheck.cfg` | `MutDropDeliverEpochCheck` | Deposed zombie worker mutates handoff (`deliver`/`renew`/`release`/`fail`/`escalate`) without `KV-13` fence | `KV22_EpochFence` (`7` states) |
| `Mut02_DropClaimEpochIncrement.cfg` | `MutDropClaimEpochIncrement` | `claim` leaves `claim_epoch = 1` across re-claims (ABA) | `KV21_MonotonicEpochs` (`6` states) |
| `Mut03_DisableExpire.cfg` | `MutDisableExpire` | Crashed claim holder never expires | `KV24_L2_StimulusConverges` (`8` states) |
| `Mut04_UnboundedRenew.cfg` | `MutUnboundedRenew` | Wedged script revives expired leases past `MaxRenewals` / `L_max` forever under `WF_vars(Expire)` | `KV24_L2_StimulusConverges` (`12` states) |
| `Mut05_BanTriedFamilies.cfg` | `MutBanTriedFamilies` | `tried_families` bans instead of wrapping on 2-family `verify` | `SR07_NoPrematureDLQ` (`8` states) |
| `Mut06_ReleaseNoReofferCount.cfg` | `MutReleaseNoReofferCount` | `claim -> release` loop leaves `reoffer_count` unchanged | `KV23_OmegaDecreases` (`5` states) |
| `Mut07_ChildBudgetOnReview.cfg` | `MutChildBudgetOnReview` | Spawning `tiebreak` fails to decrement `implement` parent's `child_budget` | `KV23_OmegaDecreases` (`9` states) |
| `Mut08_AllowStaleRoundReview.cfg` | `MutAllowStaleRoundReview` | Stale Round-1 review approves unreviewed Round-2 commit (`SM-2`) | `KV18_ReviewGateSafety` (`13` states) |
| `Mut09_DropFailedSettleGuard.cfg` | `MutDropFailedSettleGuard` | Red `settle` retried endlessly on unchanged integration head (`SM-1`) | `KV23_OmegaDecreases` (`9` states) |
| `Mut10_DropEscalationCascade.cfg` | `MutDropEscalationCascade` | Escalated stimulus leaves active sibling handoffs live (`SM-3`) | `SM3_NoLiveHandoffsWhenEscalated` (`4` states) |
| `Mut11_TwoRefGreenLand.cfg` | `MutTwoRefGreenLand` | Green `land` advances integration ref before crash, breaking `tested_commit == int_head` (`B-4`, `TR-10`) | `LandStaysRetryable` (`11` states) |
| `Mut12_DropCommitRecheck.cfg` | `MutDropCommitRecheck` | `SettleCommit`/`LandCommit` skips `bus.lock` guard re-check after mid-run `halt` (`SR-05`, `TR-02`) | `KV07_IncidentFreeze` (`8` states) |
| `Mut13_DropFailedLandGuard.cfg` | `MutDropFailedLandGuard` | Drops `int_head # failed_land_commit` on `land`; empty fix slice fast-paths broken head (`SR-10`, `TR-17`) | `LandedHeadNeverFailedLand` (`17` states) |
| `Mut14_UnboundedSlices.cfg` | `MutUnboundedSlices` | `delegate` spawns `implement` slices past `MaxSlices` without decreasing `Ω` (`SM-6`, `TR-11`) | `KV23_OmegaDecreases` (`6` states) |
| `Mut15_DropSettleEpochRecheck.cfg` | `MutDropSettleEpochRecheck` | 2-family: drops `h.claim_epoch == E_0` on `SettleCommit`; mid-`settle` `rework` ABA loses Round-2 commit (`TR-03`) | `SettledWorkIntegrated` (`10` states) |
| `Mut16_DropSettleBudgetRecheck.cfg` | `MutDropSettleBudgetRecheck` | 2-family: drops `h.child_budget == B_0` on `SettleCommit`; mid-`settle` approving review commit omitted (`TR-16`) | `ReviewWorkIntegrated` (`10` states) |
| `Mut17_DropSettleEpochRecheck3Fam.cfg` | `MutDropSettleEpochRecheck` | 3-family twin of `Mut15`: mid-`settle` `rework` settles unapproved Round-2 commit (`TR-24` P2) | `KV18_ReviewGateSafety` (`10` states) |
| `Mut18_DropSettleBudgetRecheck3Fam.cfg` | `MutDropSettleBudgetRecheck` | 3-family twin of `Mut16`: mid-`settle` rejecting `tiebreak` bypassed without `B_0` re-check (`TR-04`, `TR-24` P1) | `KV18_ReviewGateSafety` (`13` states) |
| `Mut19_PreLockLandVerifyWindow.cfg` | `MutPreLockLandVerify` | Pre-`0.1.2` `land` verifies §4.2 guards before `merge.lock` without re-verifying on acquire; queued retry fast-paths red `sync` commit (`TR-22`) | `LandedHeadNeverFailedLand` (`14` states) |
| `Mut20_DropOwnerEscalateFairness.cfg` | `MutDropEscalateFairness` | Drops stuck-only owner/human `escalate` fairness clause from `KV-24` `SpecLiteral` (`TR-26`) | `KV24_L2_StimulusConverges` (`6` states) |
| `Mut21_ReworkBase.cfg` | `MutKeepStaleBase` | Preserve a stale base on failed-settle rework and first settle | `KV17_ReworkBase` (`13` states) |
| `Mut22_ResetDeadlines.cfg` | `MutKeepDeadlines` | Keep absolute deadlines across a human reset | `KV16_ResetLease` (`5` states) |
| `Mut23_SettleBase.cfg` | `MutKeepStaleBase` | First settle merges onto the opening commit after the target has moved | `KV19_SettleOnTarget` (`7` states) |
| `Mut24_DropTargetRecheck.cfg` | `MutDropCommitRecheck` | `land` overwrites a commit pushed to the target while it ran | `KV19_TargetKeepsCommits` (`10` states) |
| `Mut25_LandSkipsRetest.cfg` | `MutLandSkipsRetest` | `land` skips the retest although the target has moved | `KV19_FastLandIsTested` (`9` states) |
| `Mut26_ParallelSkipsRetest.cfg` | `MutLandSkipsRetest` | Two stimuli land without testing them together | `CombinationTested` (`15` states) |
| `Mut27_ParallelDropsTargetRecheck.cfg` | `MutDropTargetRecheck` | `land` overwrites an outside push made while it ran | `TargetKeepsCommits` (`9` states) |
| `Mut28_ParallelOldSettleBase.cfg` | `MutSettleOldBase` | Settle on the opening commit, so the second landing is tested twice | `NoRetest` (`14` states) |

### Sync Record, Model Simplifications & Explicit Scope Boundaries (`TR-07`, `TR-11`, `TR-12`, `TR-15`, `TR-18`..`TR-28`)

- **Synced against:**
  - `spec/PROTOCOL-V2.md` (`0.1.3`, `Status: In review`, 165 lines, sha256 `ae3fba069bcf32a8b0aff9921c93e145bd345cea645762fc18768d2302998e49`, enforced automatically by `spec/tla/verify.sh`).
  - `spec/tla/KvasirProtocol.tla` (sha256 `6264959659cd7ed777c1b8e238bd2e84af9119652ad6ec108b14e2e9ccda2d43`).
  - `spec/tla/KvasirParallel.tla` (sha256 `c5e39fa33412284f63a62760d688340578b04da3b0f22c88ef0651357e772d40`).
  - `spec/tla/verify.sh` (sha256 `a284633ad7fdbbfb758ad579c5d04d29237af75a6d3e44ded82ecacc0c724676`).
  - `internal/bus/integrate.go` picks the settle base, `control.go` pins it on rework and shifts timestamps, `lifecycle.go` checks both ancestors, and `trace.go` replays optional fields for compatibility with 0.1.2.
- **State-space reductions in the model (`TR-19`):**
  1. **`ReviewOutcomes` equivalence reduction (`TR-19(a)`):** Restricts `verify` to 3 of 4 `(verdict, fidelity)` pairs (omitting `("approve", "read")`) and `tiebreak` to 3 of 4 (omitting `("reject", "read")`), since `KV-18` inspects `fidelity` only on a rejecting `verify` and an approving `tiebreak`.
  2. **`lease_fresh` timing over-approximation (`TR-19(b)`):** In safety configs with `MaxRenewals = 0` (`Renew` permanently disabled), `Claim` sets `lease_fresh = FALSE` so `Expire` is enabled immediately without an extra `TickLease` stutter step.
  3. **Empty deliveries (`TR-17`) & literal `land` fast-path:** `LandBegin`'s fast-path `fp == (target_head \subseteq int_head)` matches `KV-19.2` literally, and `AllowEmptyDeliver` enables `KV-17` reflexive deliveries (`delivered_commit == base_commit`) in `KvasirSafetyTwoFamilyWrap`, `KvasirSafetyMultiSlice`, `KvasirLivenessRedLandCrash`, and `Mut13`.
  4. **Merge/test outcome selected at commit (`TR-19(d)`):** `SettleCommit` and `LandCommit` pick the run's green/red/conflict outcome at commit time rather than at `SettleBegin` / `LandBegin`; this is trace-equivalent because no interleaving action between `Begin` and `Commit` observes the subprocess outcome, and weak fairness on green commit only forces the finite run to finish.
  5. **Rework, settle base and clock reset (0.1.3)**. `KvasirSafetyRework` and `KvasirSafetyMultiSlice` check the settle base while the target moves. Those two, `KvasirSafety` and `KvasirSafetyTwoFamilyWrap` also check both landing rules. `KvasirSafetyRebase` checks two concurrent slices over two rounds. Deliveries include both commit sets. `KV16_ResetRemaining` checks the shift for old time 0..4, UTC 0..old and deadlines 0..8. `KV16_ResetLease` checks relative freshness through the abstract drain transition. Real timestamps, ready delays and wake grace are exercised in Go. Normal renewals require a fresh lease. Mut04 retains the historical cycle of expiry and unlimited renewal.
- **Stated out-of-model limits (covered in Step 3 Go tests):**
  1. **Single stimulus & WSJF priority starvation (`TR-12`, `L3`):** Models one stimulus (`STM-0001`) with 1 external `target_branch` push. `KvasirParallel.tla` covers the shared target, `merge.lock` and worker cap. `limits.max_active_stimuli` and multi-stimulus shared-pool WSJF dispatch (under `KV-24` `0.1.3`'s finite-arrivals assumption) are covered in Step 3 Go tests.
  2. **Review `write_scope = {}` (`TR-19(c)`, `L7`):** Reviews use `write_scope = {}` in TLA+, so `KV-10` write-scope disjointness for review test scopes under `verify.test_paths` is covered in Step 3 Go scope tests.
  3. **Dual liveness fairness verification (`TR-07`, `L2`, `TR-26`):** `Next` permits `escalate` in every spec-legal state; `verify.sh` checks all 5 liveness configs under *both* `Spec` (`WF_vars(OwnerFairStep)`, fixed strategy without forced-escalation masking) and `SpecLiteral` (`KV-24` `0.1.3` literal per-verb `WF_vars` + stuck-only `OwnerEscalateFairness`, guarded by `Mut20`).
  4. **Fault episode bounds (`TR-13`, `TR-21`):** Safety configs allow unbounded `halt`/`resume`, `drain`, and `SIGKILL` episodes; liveness configs bound each to 1 episode (with `pending_head.op = "land_red"` crash recovery covered in safety by `KvasirSafetyMultiSlice.cfg` and in liveness by `KvasirLivenessRedLandCrash.cfg`).
  5. **Watcher & Go/OS layer (`TR-11`):** `watch` wake timers (`SM-5` / `MutNoOwnerWake`), integer leaky-gate arithmetic (`KV-07`), $\Phi \times \Gamma$ lattice `join` laws (`KV-09`), case-folded path/glob matching (`KV-10`), `rework` git diff containment (`KV-17`, `L6`), `human` `reset` clock rebasing (`KV-16`, `L8`), OS `flock` + `fsync` durability (`KV-03`), and `events.jsonl` trace validation (`KV-25`) are covered in Step 3.

## Reading a Failure & Updating Sync

1. Walk the TLC counterexample state-by-state (each step names its exact TLA+ action per `TR-28`) against `spec/PROTOCOL-V2.md` §4–§5 (and `internal/bus/` in Step 3).
2. If every step is legal in the spec/code, it is a **real protocol or daemon bug**—report the trace in plain CLI verbs and never weaken an invariant or drop a mutation to force a green exit.
3. If an intentional protocol change alters §4–§5 transitions, update `KvasirProtocol.tla`, re-run `bash spec/tla/verify.sh`, and update `EXPECTED_PROTO_SHA256` and the sync record above only after all 20 baseline runs pass and all 28 controls fail on their expected properties.
