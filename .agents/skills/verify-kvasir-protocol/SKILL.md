---
name: verify-kvasir-protocol
description: >-
  Model-check Kvasir Protocol 0.2.0's lease, claim_epoch fencing, the review
  gate with its two reviews of a complex change, one-step land (guards verified after merge.lock, then E_0, B_0
  and target re-checks under bus.lock), pending_head crash recovery,
  Dershowitz-Manna termination (Omega), and L1/L2 liveness (under both strategy
  OwnerFairStep and literal KV-24 fairness) with TLC across 11 baseline suites
  (16 runs) and 27 single-guard failing-mutation controls. A second, small model
  covers several stimuli in parallel (2 suites, 2 controls).
  Run whenever editing spec/PROTOCOL-V2.md, spec/tla/, or internal/bus/.
license: MIT
---

# Verify the Kvasir Protocol Kernel (`spec/tla/`)

`spec/tla/KvasirProtocol.tla` formally models the single-stimulus coordination state machines, lock ordering (`merge.lock` → `bus.lock`), and fencing guards in [`spec/PROTOCOL-V2.md`](../../../spec/PROTOCOL-V2.md) (`0.2.0`, `KV-01`..`KV-26`) using TLC across fourteen bounded baseline `.cfg` suites in `spec/tla/baselines/` (`8` safety + `6` liveness checked under **both** strategy `Spec` and literal `KV-24` `SpecLiteral`, `20` passing runs total) and thirty single-guard mandatory failing-mutation controls in `spec/tla/mutations/`.

`spec/tla/KvasirParallel.tla` models what several stimuli share: the target branch, `merge.lock` and the worker cap. It has two suites and two controls, named `Parallel*`, and takes a few seconds. It leaves out leases, reviews, crashes, halts and priorities, which the first model covers for one stimulus.

## Promises Guarded (in Plain Words)

- **`KV21_ExclusiveHolderAndWIP` & `KV21_MonotonicEpochs` (`KV-12`, `KV-13`, `KV-21`, `L14`):** At most one worker holds a live lease per handoff, every `ready` record has `claimed_by == null` (including after `rework`), `claim_epoch` strictly increases on every `claim` (never resetting on `rework`), and per-family WIP caps are never exceeded.
- **`KV22_EpochFence` & `KV22_ImmutableTerminals` (`KV-13`, `KV-22`):** A deposed ("zombie") worker from an expired, released, failed, or reworked claim can never mutate a handoff via `deliver`, `renew`, `release`, `fail`, `ask`, or holder `escalate`—even if the same family re-claims the task (ABA). Terminal statuses (`{settled, escalated, dlq}` on handoffs, `{settled, escalated}` on stimuli) are strictly immutable.
- **`KV18_ReviewGateSafety`, `SettledWorkIntegrated` & `ReviewWorkIntegrated` (`KV-18`, `KV-19`, `SM-2`, `TR-03`, `TR-04`, `TR-16`, `TR-18`, `TR-24`):** Every landed slice that requires a review was approved on its *final* `(round, delivered_commit)`. A complex slice needs a `settled` approving `tiebreak`, the second review. For a simple slice, `verify` is enough (with `settled` `tiebreak` governing over `verify`, falling back to `verify` if `tiebreak` entered `dlq`, `reproduced` rejections overriding `read`-only tiebreak approvals, and settled optional reviews not gating `land` when `requires_verify == false`). Both its final `delivered_commit` and every approving settled review's `delivered_commit` for that round are on `target_branch`.
- **`KV11_OtherVendorReviews` (`KV-11`):** The family that holds the second review of a complex slice had another vendor than the author when each claimed, even when two families share one or a family changes vendor in between.
- **`KV20_SettledSoundness` & `SM3_NoLiveHandoffsWhenEscalated` (`KV-03`, `KV-20`, `SM-3`, `TR-22`):** `land` acquires `merge.lock` *before* verifying guards and snapshotting `(E_0, B_0, T)` under `bus.lock`. A stimulus settles solely via `land`, together with its slice and with no active or escalated handoff left. Recovery completes a crashed `land` only if the target ref was written. Escalation atomically terminates all active handoffs.
- **`KV19_LandOnTarget`, `KV19_TargetKeepsCommits` & `KV19_LandedIsTested` (`KV-19`):** `land` tests the delivery merged onto the current target, never loses a target commit (including one pushed while it runs), and publishes exactly the tested commit, only if its checks passed.
- **`KV23_SingleSlice` & `KV23_OmegaDecreases` (`KV-11`, `KV-23`, `SM-1`, `SM-6`):** A stimulus never has a second `implement` handoff, and every post-`open` protocol step under `bus.lock` strictly decreases the well-founded lexicographic / Dershowitz–Manna potential `Ω(stm)`.
- **Questions (`KV-26`):** A question ends the claim, uses up one of a fixed number, and holds back `land` and `rework` when a review asked it. Only a reply to the open question counts. `KV22_EpochFence`, `KV23_OmegaDecreases`, `KV20_SettledSoundness` and `KV24_L2_StimulusConverges` check this in the `*Questions` suites.
- **`KV17_ReworkBase` (`KV-17`):** Rework after a failed `land` starts from the current target.
- **`CombinationTested`, `LandedWorkOnTarget`, `TargetKeepsCommits` & `EveryStimulusEnds` (parallel model, `KV-12`, `KV-19`):** Whatever is on the target passed the checks as one combination, not only stimulus by stimulus. Landed work stays there. Every stimulus lands or escalates.
- **`SR07_NoPrematureDLQ` (`KV-15`, `SR-07`):** `tried_families` wraps when all base-eligible families have been tried within `max_reoffers`, so a transient timeout in a 2-family `verify` never prematurely quarantines the handoff to `dlq`.
- **`KV07_IncidentFreeze` (`KV-07`, `KV-08`, `SR-05`):** While `bus.mode == "incident"`, no new stimulus, delegation, claim, rework, or landing commit occurs—even for a `land` that began under `merge.lock` before `halt`.
- **`KV24_L1_NoStrandedReady` & `KV24_L2_StimulusConverges` (`KV-24`, `TR-07`, `TR-08`, `TR-12`, `TR-26`):** Verified across all 6 liveness configs under **both** complementary fairness specifications:
  1. **`Spec` (`WF_vars(OwnerFairStep)` strategy fairness):** Forces owner escalation *only* in the two terminal stuck shapes (`EscalateHandoffStuck`, `EscalateStimulusStuck`), catching any non-owner stall where forced escalation could otherwise mask a wedged handoff.
  2. **`SpecLiteral` (`KV-24` literal fairness):** One `WF_vars` per non-`escalate` `stm.owner` verb (`delegate`, `rework`, `land`) and for `answer`, plus `WF_vars(OwnerEscalateAny /\ ~ENABLED OwnerNonEscalateAny)` (with `Mut20` proving that dropping the stuck-only `escalate` fairness clause violates **L2**).

## Run It

```bash
bash spec/tla/verify.sh            # SHA-256 sync, SANY, 9 safety, 2 parallel, 6 Spec, 6 SpecLiteral, 33 controls and 33 toggle-offs
bash spec/tla/verify.sh --quick    # Skips liveness only
TLC_TIMEOUT_SEC=1200 bash spec/tla/verify.sh  # Override default 900s per-check timeout guard
```

- **Exit 0:** `spec/PROTOCOL-V2.md` (`0.2.0`) SHA-256 matches, SANY passed, all 23 baseline runs explored 100% of their state spaces (`0 states left on queue`), and all 33 mutation configs exited `12` or `13` on their exact violation lines (`-workers 1 -fp 1`, `TR-27`) while passing when toggled off.
- **Exit 1:** `PROTOCOL-V2.md` drifted, a baseline property broke, a check timed out, OR a mutation exited with a non-violation TLC code (e.g. `11` deadlock, `75` eval error, `150`/`151` SANY error, `255` runtime exception) or missed its exact violation line.
- **Exit 2:** Java 11+, `python3`, or `spec/tla/lib/tla2tools.jar` is missing (run `bash spec/tla/setup.sh`).

## Per-Config Coverage & Stated Model Limits (`TR-05`, `TR-15`, `TR-18`..`TR-28`)

### Baseline Suites (`spec/tla/baselines/`, all runs PASS against `PROTOCOL-V2.md` `0.2.0`)

*(Verified on 2026-12-23. Each `KvasirLiveness*.cfg` runs twice: under `Spec` and under `SpecLiteral`, exploring identical reachable state graphs. The full run took about 7 minutes on the owner's Mac.)*

| Config (`spec/tla/baselines/`) | Mode | Families / Rounds | Reoffers / Renewals | Reviews / EmptyDeliv / Halt / Drain / Push / Crash | Distinct States (Depth) |
|---|---|---|---|---|---|
| `KvasirSafetyRebase.cfg` | Safety + `Ω` | `2` / `2` | `0` / `0` | `OFF` / `OFF` / `OFF` / `ON` (unb.) / `ON` / `OFF` | `1,216` (`14`) |
| `KvasirSafety.cfg` | Safety + `Ω` | `3` / `1` | `1` / `1` | `ON` / `OFF` / `ON` (unb.) / `ON` (unb.) / `ON` / `ON` (unb.) | `1,158,249` (`25`) |
| `KvasirSafetyRework.cfg` | Safety + `Ω` | `3` / `2` | `0` / `0` | `ON` / `OFF` / `OFF` / `OFF` / `ON` / `ON` (unb.) | `1,390,097` (`27`) |
| `KvasirSafetyReworkHalt.cfg` | Safety + `Ω` | `3` / `2` | `0` / `0` | `ON` / `OFF` / `ON` (unb.) / `OFF` / `OFF` / `OFF` | `1,468,736` (`26`) |
| `KvasirSafetyTwoFamilyWrap.cfg` | Safety + `Ω` | `2` / `2` | `1` / `0` | `ON` / `ON` / `OFF` / `OFF` / `ON` / `ON` (unb.) | `8,452,732` (`39`) |
| `KvasirSafetyVendor.cfg` | Safety + `Ω` | `3` (two share a vendor) / `2` | `0` / `0` | `ON` / `OFF` / `OFF` / `OFF` / `OFF` / `OFF` | `706,576` (`24`) |
| `KvasirSafetyVendorChange.cfg` | Safety + `Ω` | `3` (one moves to another vendor) / `2` | `0` / `0` | `ON` / `OFF` / `OFF` / `OFF` / `OFF` / `OFF` | `2,095,514` (`25`) |
| `KvasirSafetyQuestions.cfg` (one question) | Safety + `Ω` | `2` / `1` | `1` / `0` | `ON` / `OFF` / `ON` (unb.) / `OFF` / `OFF` / `OFF` | `929,389` (`32`) |
| `KvasirSafetyQuestionsRework.cfg` (two questions) | Safety + `Ω` | `2` / `2` | `1` / `0` | `OFF` / `OFF` / `ON` (unb.) / `OFF` / `OFF` / `OFF` | `29,734` (`24`) |
| `KvasirLiveness.cfg` | `Spec` + `SpecLiteral` | `2` / `1` | `1` / `1` | `ON` / `OFF` / `ON` (1 ep.) / `ON` (1 ep.) / `ON` / `ON` (1 ep.) | `557,933` (`29`) |
| `KvasirLivenessRework.cfg` | `Spec` + `SpecLiteral` | `2` / `2` | `0` / `0` | `ON` / `OFF` / `ON` (1 ep.) / `OFF` / `OFF` / `OFF` | `117,443` (`26`) |
| `KvasirLivenessTiebreak.cfg` | `Spec` + `SpecLiteral` | `3` / `1` | `0` / `0` | `ON` / `OFF` / `OFF` / `OFF` / `OFF` / `ON` (1 ep.) | `4,681` (`18`) |
| `KvasirLivenessLandCrash.cfg` | `Spec` + `SpecLiteral` | `2` / `2` | `0` / `0` | `OFF` / `ON` / `OFF` / `OFF` / `ON` / `ON` (1 ep.) | `2,821` (`17`) |
| `KvasirLivenessVendor.cfg` | `Spec` + `SpecLiteral` | `3` (two share a vendor) / `1` | `0` / `0` | `ON` / `OFF` / `OFF` / `OFF` / `OFF` / `OFF` | `8,385` (`15`) |
| `KvasirLivenessQuestions.cfg` (one question) | `Spec` + `SpecLiteral` | `2` / `1` | `0` / `0` | `ON` / `OFF` / `OFF` / `OFF` / `OFF` / `OFF` | `19,687` (`24`) |

| Parallel config (`spec/tla/baselines/`) | Stimuli / Workers / Rounds | Outside pushes | Checks | Distinct States |
|---|---|---|---|---|
| `ParallelSafety.cfg` | `4` / `2` / `2` | `1` | Safety, landings in any order | `76,128` |
| `ParallelProgress.cfg` | `3` / `1` / `1` | `1` | Safety and `EveryStimulusEnds` | `950` |

### Mandatory Single-Guard Failing-Mutation Controls (`spec/tla/mutations/`, `-workers 1 -fp 1`)

`Mut13` and `Mut28` guarded steps that no longer exist.

| Config | Constant Enabled | Single Guard Dropped / Bug Restored | Property Verified to Fail (`-workers 1 -fp 1`) |
|---|---|---|---|
| `Mut01_DropDeliverEpochCheck.cfg` | `MutDropDeliverEpochCheck` | Deposed zombie worker mutates handoff (`deliver`/`renew`/`release`/`fail`/`escalate`) without `KV-13` fence | `KV22_EpochFence` (`7` states) |
| `Mut02_DropClaimEpochIncrement.cfg` | `MutDropClaimEpochIncrement` | `claim` leaves `claim_epoch = 1` across re-claims (ABA) | `KV21_MonotonicEpochs` (`6` states) |
| `Mut03_DisableExpire.cfg` | `MutDisableExpire` | Crashed claim holder never expires | `KV24_L2_StimulusConverges` (`7` states) |
| `Mut04_UnboundedRenew.cfg` | `MutUnboundedRenew` | Wedged script revives expired leases past `MaxRenewals` / `L_max` forever under `WF_vars(Expire)` | `KV24_L2_StimulusConverges` (`12` states) |
| `Mut05_BanTriedFamilies.cfg` | `MutBanTriedFamilies` | `tried_families` bans instead of wrapping on 2-family `verify` | `SR07_NoPrematureDLQ` (`8` states) |
| `Mut06_ReleaseNoReofferCount.cfg` | `MutReleaseNoReofferCount` | `claim -> release` loop leaves `reoffer_count` unchanged | `KV23_OmegaDecreases` (`5` states) |
| `Mut07_ChildBudgetOnReview.cfg` | `MutChildBudgetOnReview` | Spawning `tiebreak` fails to decrement `implement` parent's `child_budget` | `KV23_OmegaDecreases` (`9` states) |
| `Mut08_AllowStaleRoundReview.cfg` | `MutAllowStaleRoundReview` | Stale Round-1 review approves unreviewed Round-2 commit (`SM-2`) | `KV18_ReviewGateSafety` (`10` states) |
| `Mut09_DropFailedLandGuard.cfg` | `MutDropFailedLandGuard` | Failed `land` retried endlessly without rework (`SM-1`) | `KV23_OmegaDecreases` (`9` states) |
| `Mut10_DropEscalationCascade.cfg` | `MutDropEscalationCascade` | Escalated stimulus leaves active handoffs live (`SM-3`) | `SM3_NoLiveHandoffsWhenEscalated` (`4` states) |
| `Mut11_RecoverUnwritten.cfg` | `MutRecoverUnwritten` | Recovery completes a `land` whose target ref was never written (`KV-03`) | `SettledWorkIntegrated` (`8` states) |
| `Mut12_DropCommitRecheck.cfg` | `MutDropCommitRecheck` | `LandCommit` skips the `bus.lock` guard re-check after mid-run `halt` (`SR-05`, `TR-02`) | `KV07_IncidentFreeze` (`8` states) |
| `Mut14_SecondSlice.cfg` | `MutSecondSlice` | `delegate` adds a second `implement` handoff to a stimulus (`SM-6`) | `KV23_SingleSlice` (`4` states) |
| `Mut15_DropLandEpochRecheck.cfg` | `MutDropLandEpochRecheck` | 2-family: drops `h.claim_epoch == E_0` on `LandCommit`; mid-`land` `rework` ABA loses Round-2 commit (`TR-03`) | `SettledWorkIntegrated` (`10` states) |
| `Mut16_DropLandBudgetRecheck.cfg` | `MutDropLandBudgetRecheck` | 2-family: drops `h.child_budget == B_0` on `LandCommit`; mid-`land` approving review commit omitted (`TR-16`) | `ReviewWorkIntegrated` (`10` states) |
| `Mut17_DropLandEpochRecheck3Fam.cfg` | `MutDropLandEpochRecheck` | 3-family twin of `Mut15`: mid-`land` `rework` lands unapproved Round-2 commit (`TR-24` P2) | `KV18_ReviewGateSafety` (`10` states) |
| `Mut18_DropLandBudgetRecheck3Fam.cfg` | `MutDropLandBudgetRecheck` | 3-family twin of `Mut16`: mid-`land` rejecting `tiebreak` bypassed without `B_0` re-check (`TR-04`, `TR-24` P1) | `KV18_ReviewGateSafety` (`13` states) |
| `Mut19_PreLockLandVerifyWindow.cfg` | `MutPreLockLandVerify` | `land` verifies guards before `merge.lock` without re-verifying on acquire (`TR-22`) | `KV18_ReviewGateSafety` (`11` states) |
| `Mut20_DropOwnerEscalateFairness.cfg` | `MutDropEscalateFairness` | Drops stuck-only owner/human `escalate` fairness clause from `KV-24` `SpecLiteral` (`TR-26`) | `KV24_L2_StimulusConverges` (`6` states) |
| `Mut21_ReworkBase.cfg` | `MutKeepStaleBase` | Rework after a failed `land` keeps the old base | `KV17_ReworkBase` (`9` states) |
| `Mut22_ResetDeadlines.cfg` | `MutKeepDeadlines` | Keep absolute deadlines across a human reset | `KV16_ResetLease` (`5` states) |
| `Mut23_LandBase.cfg` | `MutKeepStaleBase` | `land` tests the delivery on the commit it was delegated from | `KV19_LandOnTarget` (`7` states) |
| `Mut24_DropTargetRecheck.cfg` | `MutDropCommitRecheck` | `land` overwrites a commit pushed to the target while it ran | `KV19_TargetKeepsCommits` (`8` states) |
| `Mut25_PublishUntested.cfg` | `MutPublishUntested` | `land` publishes the tested merge plus commits pushed during the checks | `KV19_LandedIsTested` (`8` states) |
| `Mut26_ParallelPublishUntested.cfg` | `MutPublishUntested` | The same with several stimuli | `CombinationTested` (`7` states) |
| `Mut27_ParallelDropsTargetRecheck.cfg` | `MutDropTargetRecheck` | `land` overwrites an outside push made while it ran | `TargetKeepsCommits` (`7` states) |
| `Mut29_PublishFailed.cfg` | `MutPublishFailed` | `land` publishes the merge although its checks failed | `KV19_LandedIsTested` (`7` states) |
| `Mut30_VendorByName.cfg` | `MutVendorByName` | The second review excludes the author's family by name, not every family of its vendor | `KV11_OtherVendorReviews` (`10` states) |
| `Mut31_OneReview.cfg` | `MutOneReview` | One approving `verify` lands a complex slice | `KV18_ReviewGateSafety` (`10` states) |
| `Mut32_VendorSnapshot.cfg` | `MutVendorSnapshot` | The second review excludes the families that have the author's vendor at delegation, so one that joins it later can claim | `KV11_OtherVendorReviews` (`11` states) |
| `Mut33_FreeQuestions.cfg` | `MutFreeQuestions` | A worker can ask forever, because a question uses up nothing | `KV23_OmegaDecreases` (`5` states) |
| `Mut34_IgnoreAskedReview.cfg` | `MutIgnoreAskedReview` | A change lands while a review of it waits for an answer | `KV20_SettledSoundness` (`13` states) |
| `Mut35_AnswerAnyQuestion.cfg` (two questions) | `MutAnswerAnyQuestion` | A late reply to the first question answers the second one | `KV22_EpochFence` (`9` states) |

### Sync Record, Model Simplifications & Explicit Scope Boundaries (`TR-07`, `TR-11`, `TR-12`, `TR-15`, `TR-18`..`TR-28`)

- **Synced against:**
  - `spec/PROTOCOL-V2.md` (`0.2.0`, `Status: In review`, 168 lines, sha256 `458d00360a2e25a2fd8e139f4cc1428535b5bd19ba00619a96b5f23a6ee53b68`, enforced automatically by `spec/tla/verify.sh`).
  - `spec/tla/KvasirProtocol.tla` (sha256 `4aba6693e14e37ae51e885ca44bd3e3f30ee46aa782d4359bfc719ed0bd7f6b7`).
  - `spec/tla/KvasirParallel.tla` (sha256 `8dfababf3ec76ee469b5c9510488626e6d379d3d86a3841d3429001a86aff30e`).
  - `spec/tla/verify.sh` (sha256 `363ad711574b39fdffafdf71ff7e38a3dba2fd180b04919eebbc03f837807b82`).
  - `internal/bus/integrate.go` lands, `control.go` pins the rework base and shifts timestamps, `lifecycle.go` checks both ancestors, and `trace.go` replays events.
- **State-space reductions in the model (`TR-19`):**
  1. **`ReviewOutcomes` equivalence reduction (`TR-19(a)`):** Restricts `verify` to 3 of 4 `(verdict, fidelity)` pairs (omitting `("approve", "read")`) and `tiebreak` to 3 of 4 (omitting `("reject", "read")`), since `KV-18` inspects `fidelity` only on a rejecting `verify` and an approving `tiebreak`.
  2. **`lease_fresh` timing over-approximation (`TR-19(b)`):** In safety configs with `MaxRenewals = 0` (`Renew` permanently disabled), `Claim` sets `lease_fresh = FALSE` so `Expire` is enabled immediately without an extra `TickLease` stutter step.
  3. **Empty deliveries (`TR-17`):** `AllowEmptyDeliver` enables `KV-17` reflexive deliveries (`delivered_commit == base_commit`) in `KvasirSafetyTwoFamilyWrap` and `KvasirLivenessLandCrash`.
  4. **Merge/test outcome selected at commit (`TR-19(d)`):** `LandCommit` picks the run's green/red/conflict outcome at commit time rather than at `LandBegin`; this is trace-equivalent because no interleaving action between `Begin` and `Commit` observes the subprocess outcome, and weak fairness on green commit only forces the finite run to finish.
  5. **Rework, land base and clock reset.** Every baseline checks the land and rework bases; those with `Push` on do so while the target moves. `KvasirSafetyRebase` also checks the clock reset: `KV16_ResetRemaining` checks the shift for old time 0..4, UTC 0..old and deadlines 0..8, and `KV16_ResetLease` checks relative freshness through the abstract drain transition. Real timestamps, ready delays and wake grace are exercised in Go. Normal renewals require a fresh lease. Mut04 retains the historical cycle of expiry and unlimited renewal.
  6. **Who gives the first review.** `KV-11` lets any family give it and lets the owner exclude more. The author's family gives it only in `KvasirSafetyVendor` and `KvasirLivenessVendor`. In the others the owner excludes it.
  7. **Second reviews that gate nothing.** The bus allows a `tiebreak` when `requires_verify == false`. The model leaves it out.
  8. **Vendor changes.** `KvasirSafetyVendorChange` lets one family change vendor once, at any point. It keeps `kvasir.toml` valid under `KV-06`.
  9. **Questions.** Only the `*Questions*` suites and `Mut33` to `Mut35` ask any. A reply to any earlier question can arrive late. Reviews that ask twice are covered in one round (`Mut35` with its toggle off), and rework only without reviews. The model leaves out who answers, what the answer says and whether anybody is alerted. Go tests cover those. Liveness assumes that every question is answered or its stimulus escalated.
  10. **Smaller suites.** Two reviews per complex slice multiply the states, so `KvasirSafetyTwoFamilyWrap` no longer covers renewals or drain, and `KvasirLivenessRework` no longer covers an outside push. `KvasirSafety` and `KvasirLiveness` still cover all three for one round, and `KvasirSafetyRework` covers the push with rework. No suite combines renewals or drain with reviewed rework, and liveness is not checked for a push during reviewed rework.
- **Stated out-of-model limits (covered in Step 3 Go tests):**
  1. **Single stimulus & WSJF priority starvation (`TR-12`, `L3`):** Models one stimulus (`STM-0001`) with 1 external `target_branch` push. `KvasirParallel.tla` covers the shared target, `merge.lock` and worker cap. `limits.max_active_stimuli` and multi-stimulus shared-pool WSJF dispatch (under `KV-24`'s finite-arrivals assumption) are covered in Step 3 Go tests.
  2. **Review `write_scope = {}` (`TR-19(c)`, `L7`):** Reviews use `write_scope = {}` in TLA+, so `KV-10` containment of review test scopes in `verify.test_paths` is covered in Step 3 Go scope tests.
  3. **Dual liveness fairness verification (`TR-07`, `L2`, `TR-26`):** `Next` permits `escalate` in every spec-legal state; `verify.sh` checks all 6 liveness configs under *both* `Spec` (`WF_vars(OwnerFairStep)`, fixed strategy without forced-escalation masking) and `SpecLiteral` (`KV-24` literal per-verb `WF_vars` + stuck-only `OwnerEscalateFairness`, guarded by `Mut20`).
  4. **Fault episode bounds (`TR-13`, `TR-21`):** Safety configs allow unbounded `halt`/`resume`, `drain`, and `SIGKILL` episodes; liveness configs bound each to 1 episode (with `pending_head` crash recovery covered in safety by the suites with `Crash` on and in liveness by `KvasirLivenessLandCrash.cfg`).
  5. **Watcher & Go/OS layer (`TR-11`):** `watch` wake timers (`SM-5` / `MutNoOwnerWake`), review triggers (`KV-07`), $\Phi \times \Gamma$ lattice `join` laws (`KV-09`), case-folded path/glob matching (`KV-10`), `rework` git diff containment (`KV-17`, `L6`), `human` `reset` clock rebasing (`KV-16`, `L8`), OS `flock` + `fsync` durability (`KV-03`), and `events.jsonl` trace validation (`KV-25`) are covered in Step 3.

## Reading a Failure & Updating Sync

1. Walk the TLC counterexample state-by-state (each step names its exact TLA+ action per `TR-28`) against `spec/PROTOCOL-V2.md` §4–§5 (and `internal/bus/` in Step 3).
2. If every step is legal in the spec/code, it is a **real protocol or daemon bug**—report the trace in plain CLI verbs and never weaken an invariant or drop a mutation to force a green exit.
3. If an intentional protocol change alters §4–§5 transitions, update `KvasirProtocol.tla`, re-run `bash spec/tla/verify.sh`, and update `EXPECTED_PROTO_SHA256` and the sync record above only after all 23 baseline runs pass and all 29 controls fail on their expected properties.
