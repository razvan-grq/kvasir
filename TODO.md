# Kvasir roadmap

This file is the single public home for current work, the next planned steps and open items carried over from earlier milestones. Parked ideas and their triggers live in the [cold backlog](docs/COLD-BACKLOG.md). Completed milestones are summarized [at the end](#completed-milestones). Their full checklists and review procedures remain in Git history: `git show 2a40408:TODO.md`.

**Naming.** The current plan numbers its steps 1–7. Earlier milestones used the same "Step" numbering. Outside the current Step 1, Step 2, Step 3, Step 4, Step 5, Step 6 and Step 7 sections, names such as "Step 3.5", "Step 4", "Step 4+", "Step 4B" or "Phase 2", here, in the cold backlog and in older documents, refer to the earlier milestones.

**Status on 22 December 2026.** The CLI implements [protocol 0.1.3](spec/PROTOCOL-V2.md), which is in review. See the [README](README.md) for the offline demo, setup checks and progress view. [Hosted Linux and Windows checks passed](https://github.com/razvan-grq/kvasir/actions/runs/51120236756) on `9c376f2`.

<a id="step-1"></a>

## Step 1 — Simplify and verify

The four parts started at `2a40408` and were coordinated manually. Each received an independent cross-family review.

- [x] **1A · CI and Windows.** The [workflow](.github/workflows/ci.yml) runs Linux checks and a native Windows subset. Windows coverage still excludes the session test package, POSIX fixtures and process-group timeout ([CS-23](docs/COLD-BACKLOG.md#cs-23)).
- [x] **1B · Interrupted delivery.** [Offline tests](cmd/kvasir/t1_interruption_test.go) exercise a worker that commits and drafts a report before stopping, a successful independent review through landing and rejection of a broken implementation. Windows skips the process-group timeout under GR-56.
- [x] **1C · Documentation.** The [index](docs/README.md) separates operating instructions, plans and historical evidence. Contributor guidance and licensing remain open ([CS-22](docs/COLD-BACKLOG.md#cs-22)).
- [x] **1D · External audit.** All 33 findings were reassessed against `2a40408`. The baseline review counted 15 resolved, 11 partial, 6 open and 1 disputed. After integration, CI and validator setup moved two open findings to partial. Some conclusions depend on acceptance and verification of protocol 0.1.3. The audit records stay local.

## Step 2 — Execution records and usage

- [x] Record immutable starts and observed outcomes for provider attempts. Preserve interrupted attempts and session rebuilds.
- [x] Capture explicit provider counters, including partial and cumulative observations. Keep absent values distinct from reported zeroes.
- [x] Inspect local attempts with [kvasir usage](README.md#inspect-local-attempts-and-usage). Exercise independent tasks with the [self-hosted example](docs/examples/self-hosted/README.md).
- [x] Support one explicit continuation of a held reviewer claim with a published report. See [reviewer recovery](docs/WORKER-PLAYBOOK.md#recover-an-interrupted-reviewer) for restart and reoffer behavior.

## Step 3 — Execution identities

- [x] Record launch settings and explicit model observations separately. Keep older records readable.
- [x] Compare actor, role, harness, executor and session mode with [usage --identity](README.md#inspect-local-attempts-and-usage). Preserve missing observations and distinguish requested from served models.
- [x] Fingerprint the adapter prompt and available shared instructions without retaining their text.
- [x] Exercise a [standalone open-model probe](docs/examples/ollama/README.md) against local Ollama.
- [ ] Qualify additional provider-specific identity evidence. The bus continues to enforce review exclusions by family.

## Step 4 — Evidence and recovery

- [x] Record [check receipts](README.md#record-a-check-before-delivery) separately from usage and optionally check them at delivery.
- [x] Run a bounded local command and fingerprint its arguments and output without recording their text.
- [x] Allow [one explicit continuation](README.md#continue-an-interrupted-claim) of an interrupted claim and link the two invocations.
- [x] Test interrupted review through approval and rejection with the offline CLI.

## Step 5 — Kvasir on Kvasir

- [x] Run four concurrent development assignments through Kvasir with cross-family verification. Record delays and rework in the local trial journal.
- [x] Name 39 regression tests after the behavior they cover and preserve the Windows test selection.
- [x] Add a [protocol reading guide](docs/PROTOCOL-GUIDE.md) that maps KV-01 through KV-25 to implementation and verification evidence.
- [ ] Decide whether to reorganize the normative specification in place. Keep existing rule IDs and section references stable.

## Step 6 — Reliability and recovery

- [x] Resolve continuation paths consistently, check evidence identifiers before starting a command and report the current target for multiple settled stimuli.
- [x] Test published and interrupted reviews, owner crashes after red integration, hung workers and session loss. Check the recovery fixture against wrong-package reports.
- [x] Compare saved state with replayable event facts in `kvasir doctor`.

## Step 7 — Recovery fixes and local integration

- [x] Use the current integration ref to distinguish failed landings from stale failure records. Show corrective guidance in the watcher, owner prompt and status.
- [x] Distinguish wake deadlines from ordinary process failures and shutdown. Keep timeout evidence tied to the correct handoff.
- [x] Bound how long the session runner waits for inherited output pipes. Descendant cleanup on Windows remains a separate issue (GR-56).
- [x] Offer [focused local integration](docs/examples/self-hosted/README.md#optional-focused-integration) for self-hosted work. Keep the full default and require full CI on the combined commit before promotion.

## Open items carried forward

<a id="a-prove-the-workflow"></a>

### Step 4A · Prove the workflow: gate still open

- [ ] **Workflow gate not met.** On 20 December 2026 the owner decided to keep Step 4A open. The unmet condition is a real fix landed locally, passing the agreed checks, without human message relay. An HTTP pass or a test-only landing alone cannot establish the gate.
- [x] S4-001 recorded as a manually coordinated baseline ([example record](spec/measurements/examples/s4-001.jsonl)).
- [x] Safe local landing (GR-81, GR-81.1) closed on `abb100a`. The Step 3.5 integration gate closed at `1b97f2c`.
- [x] `kvasir init` on the owner's openEHR SDK fork, the second unrelated brownfield repository, reached a healthy `doctor` and a listening watcher in about 28 seconds (target under two minutes).
- [x] **[openEHR SDK #776](https://github.com/ehrbase/openEHR_SDK/issues/776) (S4-002): investigation ended on 20 December 2026.** A01 autonomy failed and R2 landed with assistance. The corrected SDK fix at `f5bbd952` passed a retest by one independent re-reviewer. Codex, which raised two of the findings, did not re-review it, and there is no separate written acceptance beyond the owner's SV1 dispatch.
- [x] **S4-002-SV1 · EHRbase verification on 20 December 2026.** One fresh stimulus with Claude owning, Codex implementing a verification harness and Gemini reviewing, in a disposable copy of the owner's EHRbase fork. Server reproduction 3/3, patched behavior 3/3 and the FLAT control passed on both SDK builds. Gemini approved with partial independence, and the test-only harness landed locally in one round with no corrections. SV1 autonomy passed. The SDK was accepted for SV1 with limits, and the reported EHRbase 2.38.0 / SDK 2.36.0 pair stays unverified. Harness defect H-01 (should fix) is parked. Evidence is in the local trial journal.

<a id="step-4a-5"></a>

### Step 4A.5 · Self-hosted CLI pilot (S4-003): outcome

The pilot asked whether the operator can hand over a brief and come back to an independently reviewed, tested, locally landed change. Its first task, the progress view, ended with an assisted delivery, a rejecting review and a provider quota hold. **That question remains unanswered.**

The planned CLI work was then finished in manually coordinated implement, review and fix rounds outside the pilot:

| Item | Commit |
|---|---|
| Explain progress and stalls in `kvasir status` | `1e76ae7` |
| Offline setup checks with `kvasir doctor --setup` | `e81d4bc` |
| Offline demo with `kvasir demo` ([CS-20](docs/COLD-BACKLOG.md#cs-20)) | `3d518c3` |
| README paths from clean clone to demo and to a first live claim | `ef00654` |

<a id="exit-checks-and-stop-rule"></a>

Follow-up fixes landed in later commits up to `2a40408`. The pilot's exit checks were run on the first round's candidate and recorded locally. First use, repeatability and setup passed in a maintainer rehearsal. Diagnosis passed in fixture tests, subject to review finding R1-04, which was fixed later in `95c61c7` and `90729fd`. Compatibility passed under its original condition that protocol 0.1.2 stay frozen; protocol 0.1.3 has since replaced that condition. The paid live step, provider permissions and quota, cold dependency downloads and native Windows were not verified. The exit-check table, the frozen-runner rule and the five-day stop rule are in `git show 2a40408:TODO.md`.

### Step 3.5 coverage gaps

These cases from the Step 3.5 loop tests still have only partial coverage. See [verification §4](docs/STEP-3.5-VERIFICATION.md#4-live-fixture-result-and-remaining-coverage-gaps).

- [ ] Complete the end-to-end exit-code matrix for session failures. Step 6 covers hung workers without automatic renewal and contrasts session loss with ordinary failure.
- [ ] Crash injection between an archive write and the `current.json` rename in shared context, and live provider strings for session-loss detection.
- [x] Exercise failed `settle` and `land` after an owner crash, with the watcher left running or restarted, in a real repository. Step 7 covers corrective guidance after a failed landing.
- [ ] Parked review findings from the final Step 3.5 round: GR-67 and GR-68 wake churn, GR-72 retry timing, GR-73 and GR-57 extra authentication and exit diagnostics, GR-61 operator guidance on timeouts, GR-56 Windows process-tree cleanup and additional GR-63 coverage. Revisit when evidence shows one causes lost or duplicated work, corrupted state or a stalled run.

### Deferred Go maintenance (Step 3.5 D)

Commit `d546c23` bounded drain scans and added a mode check during trace replay, which touches GR-35, GR-43 and GR-44. Whether those items are fully closed has not been verified.

- [ ] GR-24 — Add a reference oracle for accepted and refused transitions, reviews, tiebreaks, escalation, expiry, multiple stimuli and the termination measure.
- [ ] GR-42 and GR-43 — Propagate directory synchronization errors and validate event mode against replayed mode across transitions.
- [x] Compare replayed sequence, mode and record state with the saved bus files in [doctor](docs/PROTOCOL-NOTES.md#1-threat-model--single-user-local-cli-boundaries-poka-yoke-rungs).
- [ ] GR-35 and GR-44 — Avoid repeated full-log scans for drain counts, sequence lookup and torn-tail recovery. Test records spanning the read boundary.
- [ ] GR-31 — Split `GitRepo` by consumer on the next relevant interface change.

### Later: release and adaptive math

These items were planned for after a successful Step 4. They wait for that or for an owner decision.

- [x] Push the repository to GitHub. The Step 1 baseline `2a40408` is published.
- [ ] Add a release workflow that builds all five targets on one runner, with provenance: macOS and Linux on `amd64` and `arm64`, and Windows on `amd64`.
- [ ] Finalize the logo in light and dark variants.
- [ ] Wave C math once real outcome data exists: adaptive routing, reviewer diversity, `kvasir dream` compaction and nociception path hooks ([CS-05](docs/COLD-BACKLOG.md#cs-05), [vocabulary B-02](docs/VOCABULARY.md#b-candidates-from-biology)).

<a id="b-measure-repeated-runs-across-projects"></a>

## Measurement program · Steps 4B–4D

Existing baseline, fixture and pilot records are separate from the proposed controlled sample. Starting that study requires an owner decision. Keep routing manual until then ([CS-11](docs/COLD-BACKLOG.md#cs-11) and [CS-12](docs/COLD-BACKLOG.md#cs-12)). The [trial schema and methodology](spec/measurements/README.md) define the records.

### 4B · Measure repeated runs across projects

- [x] Record S4-001 in the local trial journal as a manually coordinated baseline for the Step 3.5 review. Keep #776 as the first live workflow trial.
- [x] After Gemini replied to GR-45–63, record the response, evidence-based verdict and independent fix verification separately per ID. Preserve original attribution and report confirmed, rejected and unresolved counts by reviewer overlap. Count the coverage gap separately.
- [ ] Collect **60 distinct tasks across 6 projects**, including the SDK. Select **25 of the 60 tasks** for the controlled comparisons in 4C before seeing implementation quality. Spread them across projects and risk groups. Count each task once, including failures. Link retries, revisions and additional reviewers to the original task. Exclude the S4-003 pilot, including retries and rehearsals.
- [ ] Analyze cumulative results after **15, 30 and 45 tasks**, then summarize at **60**. Use the local trial journal to track project mix, completed and incomplete comparisons, quality, cost, operator time and evidence gaps. Treat these as planning targets. Leave unsupported conclusions open.
- [ ] Record trials in a local `trials.jsonl` with stable project and task IDs and a unique run ID per attempt. Record language, build system and project-specific skills once per project, updating them when they change. Derive timings and outcomes from traces where possible.
- [ ] Before assigning each task, record the base commit, task type, expected difficulty, acceptance checks and budget. Compare Kvasir with manually coordinated families and a single family using its native workers. Match comparable tasks and rotate assignments within each task type. For repeat runs use the same starting commit, fresh sessions and no access to prior solutions.
- [ ] Join `events.jsonl` to the trial journal by run, stimulus, handoff, round and epoch where applicable. Record actual family, role, model/version, reasoning effort, CLI version, skills and observable subagent use. Mark missing data unknown.

| Hypothesis | Measures and comparison |
|---|---|
| Coordination saves operator time | Compare human minutes and intervention counts for relays, recovery and engineering decisions separately. Track failed wakes, time to first claim, elapsed time to land or stop, rework rounds and escalations. |
| Families specialize by task and role | For owner planning, count missed requirements and scope corrections against the original brief. For implementation, compare first-pass acceptance, eventual acceptance, regressions and time by task type. Record planning as owner activity. |
| Reviewer value depends on the implementer | For each ordered implementer → reviewer pair, count reviews, distinct confirmed catches by severity, false alarms, unresolved findings and defects missed but found by holdouts or later checks. Confirm with a reproducer or independent adjudication. Compare reviewers on equivalent candidates before attributing an effect to the pair. |
| Capacity and price affect the best allocation | Record observed quota limits, wait time, failovers, reported tokens and metered spend across all workers, retries and reviews. Separate subscription fees from incremental charges. Compare total spend and human minutes per accepted fix at comparable quality, including failed attempts in totals. |

- [ ] Report distinct tasks, attempts, successes and failures by project and task type, with medians, ranges, missing observations and later defects over a common follow-up window. Compare within projects first, then identify patterns that recur or reverse across projects. Flag comparisons dominated by one repository.
- [ ] State which hypotheses the data support, contradict or leave unresolved. Treat #776 as one pilot.

<a id="c-compare-review-strategies-at-equal-total-budget"></a>

### 4C · Compare review strategies at equal total budget

Run this comparison on selected fixes across projects. Use isolated experimental reviews and record results in the trial journal. Preserve [KV-11 and KV-18](spec/PROTOCOL-V2.md). Internal reviews cannot satisfy mandatory cross-family verification.

| Strategy | Reviewers for a candidate implemented by family A | Budget per reviewer |
|---|---|---|
| Same family | Two independent sessions of the same model from A | Half each |
| Different families | One session each from B and C | Half each |
| Higher effort | One fresh session of the same model from A at higher reasoning effort | Full |

- [ ] Before review, classify changes by module count, impact and sensitive paths. Freeze the candidate SHA, brief, acceptance checks, tool access and deadline. Give reviewers separate worktrees and fresh contexts without implementation discussions or other verdicts. Collect all reports before applying fixes.
- [ ] Set one total spend cap per strategy, including retries and subagents. If spend is unavailable, use the same aggregate worker-minute allowance and label it a time comparison. Record actual cost, tokens, elapsed time, operator effort and budget overruns separately. Mark unobservable usage unknown.
- [ ] Rotate family assignments across comparable tasks. To isolate reviewer diversity from independence of the implementer, repeat a subset with two B reviewers versus B and C. Hold planning and implementation fixed within each comparison.
- [ ] Adjudicate findings without reviewer labels where practical. Compare distinct confirmed defects by severity, consequential misses, false alarms, unresolved claims and overlap within each pair. Use the same holdouts and follow-up window. Count shared catches once per strategy and compare outcomes on the same candidate.
- [ ] By risk group, report when internal review appears sufficient and what extra catches, cost or delay cross-family review adds. Define acceptable miss rates before running. Leave conclusions open where evidence is sparse. Evaluate planner → implementer → reviewer combinations separately on matched tasks, recording model and effort per role.

### 4D · Optional replication on contributors' personal projects

- [ ] Once the local baseline is useful, pilot an opt-in, versioned summary export. Let contributors inspect a local file before sharing it with an owner-designated private collection. Keep code, prompts, raw traces, repository identifiers and credentials local.
- [ ] Record OS/architecture, Kvasir and CLI versions, project characteristics, available providers and actual model assignments. Accept partial comparisons and mark unavailable arms explicitly. Report external results separately before comparing matched environments and strategies.

## Completed milestones

Each summary keeps the decision, the evidence and who did the work.

- **Stack.** Go with `CGO_ENABLED=0`: one static binary for macOS, Linux and Windows, goroutines and `context` for the watcher, build-tagged file locks (`flock`, `LockFileEx`), race tests and native fuzzing. Dependencies are the standard library plus at most one pure-Go TOML or YAML parser.
- **Where the math fits.** The design math was introduced in three waves. Wave A shaped the specification and the TLA+ model: scopes, epochs, lease caps, drain and reset, the evidence lattice and event fields. Wave B became pure Go packages with property and fuzz tests: the evidence lattice, the leaky review gate with decay, WSJF priority and scope overlap and containment. Two Wave B ideas were not built. Fixed limits on active stimuli, slices and work in progress stand in for the findings-backlog cap. Overlapping write scopes are refused (`KV-10`) instead of being scheduled into conflict-free waves by graph coloring. Wave C is still open (see [Later](#later-release-and-adaptive-math)). See the [formal model](docs/FORMAL-MODEL.md).
- **Step 1 · Protocol specification.** [`spec/PROTOCOL-V2.md`](spec/PROTOCOL-V2.md) froze the handoff tuple, state machine, settlement guards, event schema and `kvasir.toml` format as `0.1.2` on 19 December 2026. Revision `0.1.3` (21 December 2026) pins rework bases, rebases deadlines and separates binary review triggers from line counts. It is in review.
- **Step 2 · TLA+ model check.** Gemini (Antigravity) model-checked the lease and epoch kernel: 6 safety and 5 liveness configurations, the liveness ones under both fairness modes (16 passing runs in all), with 20 single-guard mutation controls that fail as expected. Cross-family findings were folded into `0.1.1` and `0.1.2`. See the [TLA+ report](docs/TLA-REPORT.md) and [`spec/tla/`](spec/tla/).
- **Step 3 · Go CLI.** A static binary implements all 14 protocol verbs plus `init`, `watch`, `status`, `doctor` and `prune`. It has race, fuzz, property and lint checks and validates traces against the state machine. The reference oracle (GR-24) was deferred.
- **Step 3.5 · Named headless sessions and shared briefs.** Gemini implemented watcher dispatch, named provider sessions, adapter claims, shared context and the worker playbook, which now holds the [session reuse table](docs/WORKER-PLAYBOOK.md#4-roles--workflows). Codex and Claude reviewed independently across three rounds. On 20 December 2026, live fixture LF-004 passed on macOS with Codex, Claude Code and `agy`: rejection with a failing test, rework, fresh approval and local landing, with no reported relay or rescue. See the [verification report](docs/STEP-3.5-VERIFICATION.md).
