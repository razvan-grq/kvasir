# Kvasir roadmap

This file is the single public home for current work, the next planned steps and open items carried over from earlier milestones. Parked ideas and their triggers live in the [cold backlog](docs/COLD-BACKLOG.md). Completed milestones are summarized [at the end](#completed-milestones). Their full checklists and review procedures remain in Git history: `git show 2a40408:TODO.md`.

**Naming.** The current plan numbers its steps 1–5. Earlier milestones used the same "Step" numbering (Steps 1–4 below). Names such as "Step 3.5" or "Step 4B" always refer to the earlier milestones.

**Status at `2a40408` (21 December 2026).** The Go CLI implements [protocol 0.1.3](spec/PROTOCOL-V2.md), which is in review. `kvasir demo`, `kvasir doctor --setup` and the progress view in `kvasir status` are available; see the [README](README.md). There is no continuous integration yet, and Windows runtime behavior is unverified.

<a id="step-1"></a>

## Current work · Step 1 — Simplify and verify

Make daily multi-provider engineering rounds easier to trust and operate. Four parts start in parallel from `2a40408`. They are coordinated manually, not through the Kvasir bus. Each part gets an independent review by another family before the owner integrates it.

- [ ] **1A · CI and Windows.** Minimal, reproducible CI for pull requests and `main`, including native tests on hosted Windows ([CS-23](docs/COLD-BACKLOG.md#cs-23)). Live Windows provider qualification and a self-hosted runner come later.
- [ ] **1B · Deterministic end-to-end test of an interruption.** With the real CLI and a scripted provider, reproduce a worker that commits and drafts its report, then stops before delivering. Add a successful control through settle and land.
- [ ] **1C · Documentation.** Shorten the path from purpose to the offline demo, a first claim, operating limits and current priorities. Separate current work, parked ideas and history (part of [CS-22](docs/COLD-BACKLOG.md#cs-22)).
- [ ] **1D · External audit reconciliation.** Reassess the 33 findings of the external review against `2a40408`.

## Next steps · not started

2. **Execution records and usage.** Durable records of executions and their usage.
3. **Execution identities.** Separate the identities involved in an execution, and add coverage for open models.
4. **Evidence and recovery.** Capture delivery evidence, and make recovery of interrupted work attributable.
5. **Kvasir on Kvasir.** Move real development rounds into Kvasir and restructure the specifications.

No work on these steps has been authorized yet.

## Open items carried forward

<a id="a-prove-the-workflow"></a>

### openEHR SDK #776 pilot (S4-002)

- [ ] Finish [openEHR SDK #776](https://github.com/ehrbase/openEHR_SDK/issues/776) on the owner's fork. A01 stopped and R2 landed with assistance. Close the independent SDK re-reviews on one recorded product SHA after the ordinal, proportion, multimedia, FLAT and invalid-input checks pass. Preserve the original autonomy result.

#### S4-002-SV1 · Final EHRbase verification for #776

- [ ] **Wait for SDK acceptance and owner dispatch.** Use a fresh Kvasir stimulus and sessions in an isolated local copy of the owner's confirmed EHRbase fork. Rotate from Gemini / Codex / Claude to **Claude owning, Codex implementing the verification harness and Gemini independently reviewing**. Keep SDK and server production code frozen.
- [ ] **Compare the same server revision with two SDK builds.** Prove the loaded SDK identities at runtime. Submit the three unchanged generated STRUCTURED examples using synthetic data, check persisted values and repeated events, and retain the ordinal FLAT control. Record the reported version pair separately when it differs. A baseline pass cannot count as a fix.
- [ ] **Measure the workflow.** Capture setup, bootstrap, handoff and review timings, stalls, wake failures, intervention counts and minutes by actor, observed usage, independent verdict, local target and cleanup. Keep server reproduction, patched behavior and autonomy separate in the trial journal. This is an uncontrolled pilot outside 4B/C.
- [ ] **Stop after 90 minutes from setup or one implementation plus at most one focused harness correction and fresh retest, whichever comes first.** Stop early on verified completion or a decisive blocker. Record unrelated defects and missing evidence, then close this investigation without automatic reruns, production fixes or a wider review.
- [ ] **Decide the 4A workflow gate once.** Require evidence of a real locally landed fix passing the agreed checks without human message relay. Record any unmet condition for an explicit owner decision. An HTTP pass or a test-only landing alone cannot establish that gate.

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

Follow-up fixes landed in later commits up to `2a40408`. The pilot's exit checks for first use, repeatability, setup and diagnosis passed in a maintainer rehearsal recorded locally. The paid live step, provider permissions and quota, cold dependency downloads and native Windows were not verified.

### Step 3.5 coverage gaps

These cases from the Step 3.5 loop tests still have only partial coverage. See [verification §4](docs/STEP-3.5-VERIFICATION.md#4-live-fixture-result-and-remaining-coverage-gaps).

- [ ] Deterministic fake-adapter tests for hung commands with no automatic renewal, and an end-to-end exit-code matrix for every session failure.
- [ ] Crash injection between an archive write and the `current.json` rename in shared context, and live provider strings for session-loss detection.
- [ ] Crash the owner after a red `settle` and before `rework`, with and without a watcher restart, and the corresponding failed `land` path, as a multi-process test against a real repository.

### Deferred Go maintenance (Step 3.5 D)

Commit `d546c23` bounded drain scans and added a mode check during trace replay, which touches GR-35, GR-43 and GR-44. Whether those items are fully closed has not been verified.

- [ ] GR-24 — Add a reference oracle for accepted and refused transitions, reviews, tiebreaks, escalation, expiry, multiple stimuli and the termination measure.
- [ ] GR-42 and GR-43 — Propagate directory synchronization errors and validate event mode against replayed mode across transitions.
- [ ] GR-35 and GR-44 — Avoid repeated full-log scans for drain counts, sequence lookup and torn-tail recovery. Test records spanning the read boundary.
- [ ] GR-31 — Split `GitRepo` by consumer on the next relevant interface change.

### Release

- [x] Publish the repository on GitHub. `main` is at `2a40408`.
- [ ] Add a release workflow for the five build targets, with provenance.
- [ ] Finalize the logo in light and dark variants.

<a id="b-measure-repeated-runs-across-projects"></a>

## Measurement program · Steps 4B–4D, not started

This research plan was to follow Step 4A.5. It starts only after an owner decision. Keep routing manual until then ([CS-11](docs/COLD-BACKLOG.md#cs-11) and [CS-12](docs/COLD-BACKLOG.md#cs-12)). The [trial schema and methodology](spec/measurements/README.md) define the records.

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
- **Where the math fits.** The design math was introduced in three waves. Wave A shaped the specification and the TLA+ model: scopes, epochs, lease caps, drain and reset, the evidence lattice and event fields. Wave B became pure Go packages with property and fuzz tests: lattice operations, the leaky gate, backpressure and scope coloring. Wave C waits for real outcome data: adaptive routing, reviewer diversity, `kvasir dream` compaction and nociception path hooks ([CS-05](docs/COLD-BACKLOG.md#cs-05), [vocabulary B-02](docs/VOCABULARY.md#b-candidates-from-biology)). See the [formal model](docs/FORMAL-MODEL.md).
- **Step 1 · Protocol specification.** [`spec/PROTOCOL-V2.md`](spec/PROTOCOL-V2.md) froze the handoff tuple, state machine, settlement guards, event schema and `kvasir.toml` format as `0.1.2` on 19 December 2026. Revision `0.1.3` (21 December 2026) pins rework bases, rebases deadlines and separates binary review triggers from line counts. It is in review.
- **Step 2 · TLA+ model check.** Gemini (Antigravity) model-checked the lease and epoch kernel: 6 safety and 5 liveness configurations, with 20 single-guard mutation controls that fail as expected. Cross-family findings were folded into `0.1.1` and `0.1.2`. See the [TLA+ report](docs/TLA-REPORT.md) and [`spec/tla/`](spec/tla/).
- **Step 3 · Go CLI.** A static binary implements all 14 protocol verbs plus `init`, `watch`, `status`, `doctor` and `prune`. It has race, fuzz, property and lint checks and validates traces against the state machine. The reference oracle (GR-24) was deferred.
- **Step 3.5 · Named headless sessions and shared briefs.** Gemini implemented watcher dispatch, named provider sessions, adapter claims, shared context and the worker playbook. Codex and Claude reviewed independently across three rounds. On 20 December 2026, live fixture LF-004 passed on macOS with Codex, Claude Code and `agy`: rejection with a failing test, rework, fresh approval and local landing, with no reported relay or rescue. See the [verification report](docs/STEP-3.5-VERIFICATION.md).
- **Step 4A · Prove the workflow.** S4-001 was recorded as a manually coordinated baseline ([example record](spec/measurements/examples/s4-001.jsonl)). Safe local landing (GR-81, GR-81.1) closed on `abb100a`. The Step 3.5 integration gate closed at `1b97f2c`. `kvasir init` on the openEHR SDK fork reached a healthy `doctor` and a listening watcher in about 28 seconds. The #776 pilot is still open (see above).
