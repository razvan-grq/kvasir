# Protocol reading guide

This guide helps operators and contributors find the right part of the [protocol specification](../spec/PROTOCOL-V2.md). It adds no rules. If it disagrees with the specification, follow the specification and report the mismatch.

The specification is version 0.2.0 and is **in review**. The [TLA+ report](TLA-REPORT.md) is historical evidence for 0.1.2, so do not cite it for current behavior. The [current model](../spec/tla/KvasirProtocol.tla) and its [runner](../spec/tla/verify.sh) target 0.2.0.

New to the vocabulary? Start with the [glossary](GLOSSARY.md). For commands and day-to-day steps, use the [worker playbook](WORKER-PLAYBOOK.md).

## Find your task

Section numbers (§) are those of the specification.

| Task | Read | Then |
|---|---|---|
| Set up a repository | [§2](../spec/PROTOCOL-V2.md#2-configuration-kvasirtoml-holdouts--operating-modes): the `kvasir.toml` example, then KV-06 | [Safe landing setup](WORKER-PLAYBOOK.md#8-safe-local-landing--working-branch-setup-gr-81) |
| Split work into stimuli and handoffs | KV-10 and KV-11 in [§3](../spec/PROTOCOL-V2.md#3-data-model-evidence-lattice--scopes) | KV-12 for work limits and priority |
| Claim, renew or give up work | [§4.1](../spec/PROTOCOL-V2.md#41-handoff-transitions), then KV-12 to KV-15 | KV-05 for the worktree you receive |
| Ask a question or answer one | KV-26 and the §4.1 `ask` and `answer` rows | [Playbook](WORKER-PLAYBOOK.md#6-manual-takeover-escalation--exit) for when to ask |
| Deliver an implementation | KV-17 in [§5](../spec/PROTOCOL-V2.md#5-delivery-verification-holdouts--landing), KV-09 for the evidence floor | KV-07 to see whether review becomes mandatory |
| Review or break a tie | KV-11 for eligibility, KV-10 and KV-17 for files you may add | KV-18 for how verdicts combine |
| Rework after a rejection or failed land | §4.1 `rework` row, KV-17 | KV-18 for the reproducer |
| Land a stimulus | KV-18, then **KV-19** and the `land` row in [§4.2](../spec/PROTOCOL-V2.md#42-stimulus--bus-transitions) | KV-03 for the checked-out target refusal |
| Stop, resume or escalate | KV-07, KV-08 and KV-20 | §4.2 `halt`, `resume` and `escalate` rows |
| Recover from a crash, clock jump or retry storm | KV-03, KV-04 and KV-16 | [Protocol notes](PROTOCOL-NOTES.md) for accepted trade-offs |
| Read or validate the event log | [§7](../spec/PROTOCOL-V2.md#7-telemetry-schema-eventsjsonl) and KV-25 | [Event fields](#event-fields) below |
| Change protocol code | The rule, its §4 row, then its [crosswalk](#crosswalk) entry | [§6](../spec/PROTOCOL-V2.md#6-formal-invariants-tla--property-test-targets) for the properties to preserve |

## How the sections fit together

- **[§1](../spec/PROTOCOL-V2.md#1-topology-isolation--storage)** covers ownership, storage, locks, time and git refs. Every later section relies on it.
- **§2** holds the configuration example and KV-06, which says which fields are required and which have defaults. The example shows optional fields too. Launcher settings such as `wake_tier` are outside the protocol; see the [playbook](WORKER-PLAYBOOK.md#model-and-effort-per-tier).
- **§3** has the record table: value types, bus, stimulus and handoff. Look up a field there, then find what changes it in §4.
- **§4** has the two transition tables. §4.1 covers handoffs; §4.2 covers stimuli and the bus. Read a row across: verb, actor, guards, result. The guards name the rules to follow next.
- **§5** expands the `deliver` and `land` rows into steps.
- **§6** states properties that hold across the other sections. It adds no commands.
- **§7** defines what each verb writes to the log.

### Refusals

The convention is at the top of the specification, before §1. A refused call changes nothing, with the exception stated there for expired leases during `claim`. Two points are easy to miss:

- Recovery under KV-03 runs when any verb takes the bus lock, before that verb's own guards. A refused call can therefore follow a completed recovery.
- A failed `land` is a recorded outcome, not a refusal. It changes state and appends an event.

A refusal message usually names a rule ID. [`errors.go`](../internal/bus/errors.go) lists the exit codes. The ID can name a related rule: refusing to land on a checked-out target reports KV-19, although the inspection requirement is in KV-03.

## Crosswalk

These are starting points, not proof of full coverage. Paths and names were checked on 23 December 2026.

- **Code** names a function in the linked file.
- **Tests** are Go test functions. Run one with `go test -run '^Name$' ./internal/bus`, changing the package as shown. Tests with issue-based names are omitted because those names may change. "No test cited" can therefore mean that one exists under such a name.
- **Model** names are definitions in [`KvasirProtocol.tla`](../spec/tla/KvasirProtocol.tla). `Mut` names are failing controls in [`mutations/`](../spec/tla/mutations/). The model is bounded and covers one stimulus. [`KvasirParallel.tla`](../spec/tla/KvasirParallel.tla) covers the target, merge lock and worker cap shared by several.
- **Actor duty or gap** says what the bus cannot check, or what the cited evidence leaves out.

### §1 Topology, isolation and storage

| Rule | Topic | Code | Tests and model | Actor duty or gap |
|---|---|---|---|---|
| KV-01 | Stimulus owner | `OpenStimulus`, `Delegate` in [`lifecycle.go`](../internal/bus/lifecycle.go); `checkLandGuards` in [`integrate.go`](../internal/bus/integrate.go); `validateRework` in [`control.go`](../internal/bus/control.go) | `TestEndToEndReviewAndLand` (`internal/bus`), owner path only | Actor names are declared, not authenticated. No Go test asserts that a non-owner is refused |
| KV-02 | Vendor isolation | None: the bus does not validate it | None | **Actor duty.** Stay out of other vendors' private directories and the primary checkout |
| KV-03 | Storage, locks, recovery | `commitTxn`, `replayTxnIfPresent` in [`store.go`](../internal/bus/store.go); `withBusLock`, `withMergeLock`, `recoverPendingHeads` in [`bus.go`](../internal/bus/bus.go) | `TestMergeLockBoundedWaitReturns75`, `TestPendingLandAdvancedTarget`, `TestUnlockedGitAndStaleDelivery` (`internal/bus`); `TestKilledLandCheckBlocksNextLand`, `TestKilledLandRefUpdateBlocksRecovery` (`cmd/kvasir`); `RecoverPendingHead`, `Mut11` | The model does not cover file locks or disk sync. It assumes that no command of a crashed `land` is still running when recovery starts, which the inherited locks ensure |
| KV-04 | Event order and clock | `busNow`, `nextClock` in [`bus.go`](../internal/bus/bus.go) | `TestProtocol13TraceChecks`, `TestResetTranslatesLiveDeadlines` (`internal/bus`) | The model does not cover real timestamps |
| KV-05 | Worktrees and refs | `claimAttempt`, `worktreeStart` in [`lifecycle.go`](../internal/bus/lifecycle.go); `validateAllowedRef`, `CreateWorktree` in [`git.go`](../internal/worktree/git.go) | `TestClaimSetupRejectsExistingWorktree` (`internal/worktree`); `TestReworkOnMovedTarget` (`cmd/kvasir`) | Raw `git` commands bypass the ref restriction. No Go test asserts refusal of a disallowed ref |

### §2 Configuration and operating modes

| Rule | Topic | Code | Tests and model | Actor duty or gap |
|---|---|---|---|---|
| KV-06 | Configuration and holdouts | `Config.Validate` in [`model/config.go`](../internal/model/config.go); `DecodeConfig`, `LoadHoldoutProvider` in [`worktree/config.go`](../internal/worktree/config.go) | `TestConfigValidationWSJFAndPotentialOrder`, `TestConfigFamiliesAndReviewers` (`internal/model`); `TestDecodeConfigGuards`, `TestTOMLConfigLoaderReadsTargetHeadNotWorkingTree`, `TestHoldoutFileProvider` (`internal/worktree`) | Commit configuration changes to the target branch, or the bus will not see them. Agents running as the same user can read the holdout file. The bus does not check that a declared `vendor` is true |
| KV-07 | Modes and review gate | `IsComplex` in [`gate.go`](../internal/model/gate.go); `commitDeliver` in [`lifecycle.go`](../internal/bus/lifecycle.go) | `TestReviewGateTriggers` (`internal/model`); `TestBinaryDelivery` (`cmd/kvasir`); `KV07_IncidentFreeze`, `Mut12` | The model covers modes, not the review triggers |
| KV-08 | Halt and resume | `Halt`, `Resume` in [`control.go`](../internal/bus/control.go); `collectAlerts` in [`watcher.go`](../internal/watch/watcher.go) | `TestPreClaimExpireSweepHaltResetAndRace` (`internal/bus`); `TestCLIExitCodesAndHaltResume` (`cmd/kvasir`); `TestWatcherWakeGraceAndOwnerAndAlerts` (`internal/watch`); `Halt`, `Resume` | Alerts are a recommendation. They need `notify_cmd` and a running watcher |

### §3 Data model, evidence and scopes

| Rule | Topic | Code | Tests and model | Actor duty or gap |
|---|---|---|---|---|
| KV-09 | Evidence floor | `AtLeast`, `Join`, `MinEvidence` in [`evidence.go`](../internal/model/evidence.go) | `TestEvidenceProductLatticeLawsExhaustive`, `TestMinEvidenceFloorsAndJSONV2Validation` (`internal/model`) | **Actor duty.** State only evidence you have; the bus checks the declared level, not its truth |
| KV-10 | Scopes | `ParseScopeEntry`, `ScopesOverlap`, `TestPathsContainScope` in [`scope.go`](../internal/model/scope.go); `validateDelegateScopes` in [`lifecycle.go`](../internal/bus/lifecycle.go) | `TestParseScopeEntryValidation`, `TestScopeOverlapContainmentAndTestPaths` (`internal/model`) | Owners choose the scopes. The bus does not compare the scopes of different stimuli; a clash shows up as a merge conflict in `land`. Reviews have empty write scopes in the model |
| KV-11 | Duplicates, review lineage, rounds | `findByDedupeKey`, `initImplementHandoff`, `initReviewHandoff`, `consumeChildBudget` in [`lifecycle.go`](../internal/bus/lifecycle.go); `Config.BaseEligible` in [`model/config.go`](../internal/model/config.go) | `TestEndToEndReviewAndLand`, `TestDelegateRejectsExistingHandoffID`, `TestStimulusHasOneSlice`, `TestComplexChangeNeedsSecondReviewFromAnotherVendor`, `TestChangedVendorsCannotGiveAuthorsVendorSecondReview`, `TestStatefulModelDST` (`internal/bus`); `DelegateVerify`, `DelegateTiebreak`, `KV11_OtherVendorReviews`, `KV23_SingleSlice`, `Mut07`, `Mut14`, `Mut30`, `Mut32` | **Actor duty.** Review in a session that did not write the change, and finish the second review before reading the first. |

### §4 Queue, leases and state machines

| Rule | Topic | Code | Tests and model | Actor duty or gap |
|---|---|---|---|---|
| KV-12 | Eligibility, limits, dispatch order | `Claim`, `selectBestReady`, `betterCandidate` in [`lifecycle.go`](../internal/bus/lifecycle.go); `collectReadyWakes` in [`watcher.go`](../internal/watch/watcher.go) | `TestConfigValidationWSJFAndPotentialOrder` (`internal/model`); `TestClaimRetriesOnce`, `TestPreClaimExpireSweepHaltResetAndRace` (`internal/bus`); `EligibleFamilies` | `claim` may return a different handoff from the one in the wake. Priority order is not modeled. Wake timing is a recommendation |
| KV-13 | Epoch fence | `requireHolderFence` in [`lifecycle.go`](../internal/bus/lifecycle.go); `authorizeHandoffEscalate` in [`control.go`](../internal/bus/control.go) | `TestUnlockedGitAndStaleDelivery` (`internal/bus`); `KV22_EpochFence`, `Mut01`, `Mut02` | Holders must pass their own epoch and stop once they lose the claim |
| KV-14 | Lease and renewal cap | `commitClaim`, `commitRenew`, `resolveLeaseBounds` in [`lifecycle.go`](../internal/bus/lifecycle.go) | `TestRenewAfterExpiry` (`internal/bus`); `Renew`, `Mut04` | No Go test asserts refusal at the renewal count or hard deadline |
| KV-15 | Retry rotation and dead letters | `reofferOrDLQ`, `applyReofferFields` in [`control.go`](../internal/bus/control.go) | `TestDelegateRejectsExistingHandoffID`, `TestPreClaimExpireSweepHaltResetAndRace` (`internal/bus`); `SR07_NoPrematureDLQ`, `Mut05`, `Mut06` | The model does not cover backoff durations |
| KV-16 | Drain and clock reset | `Reset`, `validateHumanReset`, `shiftDeadlines`, `maybeAutoDrain` in [`control.go`](../internal/bus/control.go) | `TestResetTranslatesLiveDeadlines`, `TestResetTranslatesWakeGrace`, `TestDrainUsesPendingEvents` (`internal/bus`); `KV16_ResetRemaining`, `KV16_ResetLease`, `Mut22` | A person must decide to run the manual reset |
| KV-26 | Questions | `Ask`, `Answer` in [`question.go`](../internal/bus/question.go); `collectQuestionAlerts` in [`watcher.go`](../internal/watch/watcher.go); `checkQuestion` in [`trace.go`](../internal/bus/trace.go) | `TestQuestionPausesHandoffUntilAnswered`, `TestStatefulModelDST` (`internal/bus`); `TestWatcherAsksOwnerThenPerson`, `TestWatcherOnceReachesQuestionBehindOtherWakes` (`internal/watch`); `Ask`, `Answer`, `Mut33`, `Mut34`, `Mut35` | The bus cannot tell whether a question was needed or an answer is right |

### §5 Delivery, review and landing

| Rule | Topic | Code | Tests and model | Actor duty or gap |
|---|---|---|---|---|
| KV-17 | Delivery guards and rework base | `deliveryDiff`, `checkDeliverScope` in [`lifecycle.go`](../internal/bus/lifecycle.go); `commitRework` in [`control.go`](../internal/bus/control.go); `Diff` in [`git.go`](../internal/worktree/git.go) | `TestReworkAfterPeerLanding` (`internal/bus`); `TestReworkOnMovedTarget` (`cmd/kvasir`); `TestDiffSpecialEntries`, `TestMixedBinaryDiff` (`internal/worktree`); `KV17_ReworkBase`, `Mut21` | **Actor duty.** Merge the pinned base before testing. The bus checks ancestry, not when you ran tests |
| KV-18 | Review verdicts | `ReviewGateSatisfied`, `RejectingReproducerCommit` in [`review.go`](../internal/model/review.go) | `TestReviewGateKV18TruthTable` (`internal/model`); `KV18_ReviewGateSafety`, `Mut08` | The bus cannot tell whether an approval involved real testing |
| **KV-19** | `land` | `Land`, `landPhase1`, `mergeAndCheck`, `recheckLand`, `advanceTarget` in [`integrate.go`](../internal/bus/integrate.go) | `TestLandChecksOnceOnCurrentTarget`, `TestLandRefusesRedCommitQueuedRetry`, `TestStatefulModelDST` (`internal/bus`); `SettledWorkIntegrated`, `ReviewWorkIntegrated`, `KV19_LandOnTarget`, `KV19_TargetKeepsCommits`, `KV19_LandedIsTested`, `Mut09`, `Mut15` to `Mut19`, `Mut23` to `Mut25`, `Mut29`; `CombinationTested`, `Mut26`, `Mut27` (parallel) | Keep the target branch out of every checkout. No Go test runs `holdout_cmd` through `land`. Cleanup keeps a review ref that is not merged |
| KV-20 | Completion and escalation | `Escalate`, `cascadeEscalate` in [`control.go`](../internal/bus/control.go) | `TestTraceRejectsInvalidTransitions` (`internal/bus`), log replay only; `KV20_SettledSoundness`, `SM3_NoLiveHandoffsWhenEscalated`, `Mut10` | A holder can escalate the whole stimulus. The cited Go test does not check saved handoff records |

### §6 Formal invariants

| Rule | Topic | Code | Tests and model | Actor duty or gap |
|---|---|---|---|---|
| KV-21 | One holder, rising epochs | `commitClaim` in [`lifecycle.go`](../internal/bus/lifecycle.go) | `TestStatefulModelDST` (`internal/bus`); `KV21_ExclusiveHolderAndWIP`, `KV21_MonotonicEpochs`, `Mut02` | The Go test uses 64 fixed seeds and three stimuli |
| KV-22 | Fencing and final states | `requireHolderFence` in [`lifecycle.go`](../internal/bus/lifecycle.go) | `TestStatefulModelDST` (`internal/bus`); `KV22_EpochFence`, `KV22_ImmutableTerminals`, `Mut01` | The Go test checks final handoff statuses, not whole records or stimulus statuses |
| KV-23 | Single slice and termination | `checkOpenLimits`, `findImplement` in [`lifecycle.go`](../internal/bus/lifecycle.go); `PotentialTuple` in [`records.go`](../internal/model/records.go) | `TestConfigValidationWSJFAndPotentialOrder` (`internal/model`); `KV23_SingleSlice`, `KV23_OmegaDecreases`, `Mut06`, `Mut07`, `Mut09`, `Mut14` | The bus does not compute the full measure at run time. The Go test covers only claim, renew and deliver steps. The active-stimulus limit is not modeled |
| KV-24 | Progress | `SweepExpired` in [`bus.go`](../internal/bus/bus.go), called by the watcher | `TestWatcherRunDeterministicSynctest` (`internal/watch`), sweep timing only; `KV24_L1_NoStrandedReady`, `KV24_L2_StimulusConverges`, `Mut03`, `Mut04`, `Mut20` | Progress depends on the assumptions in the rule: healthy families, owners who act, and `watch` or later claims to expire leases. The code cannot enforce them |

### §7 Telemetry

| Rule | Topic | Code | Tests and model | Actor duty or gap |
|---|---|---|---|---|
| KV-25 | Event log and validator | `ValidateTrace` in [`trace.go`](../internal/bus/trace.go); `Event.MarshalJSON` in [`records.go`](../internal/model/records.go) | `TestProtocol13TraceChecks`, `TestTraceRejectsNullExtensions`, `TestTraceRejectsInvalidTransitions`, `TestEventModeMatchesReplay`, `TestHaltAsFirstEventKeepsTraceValid` (`internal/bus`) | The validator checks keys, order, epochs, modes and status changes. It does not replay every §4 guard, such as scope overlap or the review gate, or compare the log with saved records. Not modeled |

## Event fields

The §7 table is the schema. Start with its **Every Event** row, then add the row for the verb. The rows below explain fields that may be absent. Logs written before 0.2.0 are not readable.

| Field | Appears on | If absent |
|---|---|---|
| `has_binary` | `deliver`, `land` | Means false. The writer omits it when false |
| `rework_base` | `rework` after a failed land | No pinned base was recorded. It must not be null or empty |
| `land_base` | `land` | Every current `land` event has it. It must not be null or empty |
| `clock_shift_ns` | `reset` by a person | Validated under the older reset rule. It must not be null |

Current code differs from the table in these ways:

- It writes `recovered: true` on a `land` completed by crash recovery, and `reason` on `halt`. The §7 table lists neither use.
- It always writes `tokens_in` and `tokens_out` as `0`, `holdout_failed_count` as `null` and `touched_read` as `[]`. Treat these as not measured.
- `setup_ms` and `wall_ms` are measured only for `land`. On `deliver` they are `0`.

## Keep this guide accurate

When a rule, function or test named here changes, update its row. Check that KV-01 to KV-26 each still have a row, that links resolve and that cited tests exist. Changes to the rules themselves belong in the specification.
