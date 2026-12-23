# Kvasir cold backlog

The offline demo (CS-20), the README walkthroughs and offline setup checks (parts of CS-14, CS-21 and CS-22) shipped as the planned [Step 4A.5](../TODO.md#step-4a-5) CLI work. Reproducible CI (CS-23) and part of CS-22 are in [Step 1](../TODO.md#step-1) of the roadmap. The remaining work below stays parked. "Step 4", "Step 4+" and "Phase 2+" in the triggers refer to the earlier milestone numbering in the roadmap, not to its current Steps 1–5. Priority reflects what we can learn from the next runs, how much a failure would cost the operator and how much evidence a decision needs. IDs stay stable.

| Priority | When to revisit | Ideas in suggested order |
|---|---|---|
| [1](#1-watch-the-next-runs) | Watch the next runs | [CS-14 Permissions](#cs-14), [CS-02 Comparable evaluations](#cs-02), [CS-08 Brief fidelity](#cs-08) |
| [1](#first-time-users) | Prepare for wider use and contributions | [CS-21 Compatibility](#cs-21), [CS-22 Contributor guidance](#cs-22), [CS-23 CI](#cs-23) |
| [2](#2-compare-across-projects) | Compare equivalent work across projects | [CS-13 Review intensity](#cs-13), [CS-09 Model choice](#cs-09), [CS-11 Cost and quota](#cs-11) |
| [2](#2-compare-across-projects) | Make a real trial reproducible | [CS-24 Case study and comparative results](#cs-24) |
| [3](#3-investigate-recurring-interventions) | Investigate recurring interventions | [CS-07 Owner handover](#cs-07), [CS-06 Operator summaries](#cs-06), [CS-01 Subagent coordination](#cs-01) |
| [4](#4-wait-for-reliable-outcomes) | Wait for enough adjudicated outcomes | [CS-05 Adaptive routing](#cs-05), [CS-12 Family pairing](#cs-12) |
| [5](#5-wait-for-a-new-use-case-or-bottleneck) | Wait for a new use case or bottleneck | [CS-03 Planning handoffs](#cs-03), [CS-04 Exploration](#cs-04), [CS-10 SQLite](#cs-10), [CS-15 Trial collection](#cs-15) |
| [5](#future-worker-options) | Wait for a workload that needs another execution environment or team | [CS-16 Local inference](#cs-16), [CS-17 Remote workers](#cs-17), [CS-25 Same-family team review](#cs-25), [CS-18 Cross-team approvals](#cs-18), [CS-19 Trusted peers](#cs-19) |

Revisit an item only when its trigger appears in real [Step 4 runs](../TODO.md#b-measure-repeated-runs-across-projects) or later. Pair `events.jsonl` with the trial journal. Record failures before delegation in the journal even when no bus trace exists. Any proposal that changes the protocol or the event schema needs a separate owner decision.

## 1. Watch the next runs

LF-001 and LF-002 both stopped before delegation. Start by measuring what it takes to get work moving. Once work lands, compare independent tasks and check that passing tests actually cover the brief.

<a id="cs-14"></a>

### CS-14 · Project-specific permission discovery

Offline setup checks shipped as `kvasir doctor --setup` in [Step 4A.5](../TODO.md#step-4a-5). Keep active permission probes parked. A future check could test required operations by project, role and provider in a disposable worktree, verify actual effects and propose narrowly scoped grants for operator approval. Never expand permissions automatically.

- **Why wait** — LF-001 and LF-002 stopped before delegation on a single fixture. Provider defaults, quota and host restrictions can look like missing project permissions.
- **Trigger** — Revisit if Step 4 trial journals and corresponding `events.jsonl` traces show recurring permission failures or repeated manual setup across projects. Include pre-delegation failures in the journal even when no trace exists. Compare affected operations, recovery, operator decisions and hands-on minutes across the next runs.

<a id="cs-02"></a>

### CS-02 · Comparable family evaluations

A possible `kvasir bench` would run the same slice in twin worktrees at an identical `base_commit`. Planted defects could measure how precise reviews are and how often two families miss the same defect. Record model identity in the journal for now. A future `model_id` event field would require a schema revision.

- **Why wait** — First exercise the Go bus, worktree runner and holdout checks. The manually coordinated S4-001 review covers one task. The original estimate of roughly 40–60 slices for passive Beta intervals depends on the outcomes observed.
- **Trigger** — Before enabling [adaptive routing](FORMAL-MODEL.md#ideas-that-are-not-built), or when choosing default `[roles]` rankings across 3+ families.

<a id="cs-08"></a>

### CS-08 · Binding a brief to a handoff

An immutable brief reference pinned at `delegate` could give `verify` and `tiebreak` an explicit contract. The bus currently checks write scope, ancestry (KV-17), evidence (KV-09) and integration (KV-19). It records `read_scope` without enforcing it. Reviewers judge intent under KV-18.

- **Why wait** — Step 3.5 already supplies adapter-owned briefs outside the bus. Measure how often intent is lost and who can check it before proposing an optional protocol field or automated acceptance checks.
- **Trigger** — Step 4 runs show slices that settle green yet miss what the owner asked for, or reviewers disagreeing about what was asked.

<a id="first-time-users"></a>

### First-time users

<a id="cs-20"></a>

**CS-20 · Offline demo** shipped as `kvasir demo` in [Step 4A.5](../TODO.md#step-4a-5).

<a id="cs-21"></a>

### CS-21 · Compatibility across environments

The clean-clone walkthrough and live setup instructions shipped in the [README](../README.md) during [Step 4A.5](../TODO.md#step-4a-5). Keep a broader compatibility table parked.

- **Acceptance** — Record dated OS, architecture, provider CLI and version, fresh launch, resume, known constraints and evidence links. Distinguish cross-builds, offline checks and live turns.
- **Trigger** — A second environment repeats manual setup or a new user reports different behavior. Feed recurring permission failures into [CS-14](#cs-14).

<a id="cs-22"></a>

### CS-22 · Public repository cleanup and contributor guidance

The two README paths shipped in [Step 4A.5](../TODO.md#step-4a-5) without dependencies on private context. [Step 1C](../TODO.md#step-1) added the documentation index and condensed the roadmap. Keep the README focused on purpose, demonstrated behavior and limitations. Give current priorities and decision gates one public home. Trim historical review instructions from the active plan while preserving decisions and evidence in versioned documentation. Keep private operational records local.

Add a short `CONTRIBUTING.md` covering setup, verification, commit conventions, frozen files and how to report a reproducible failure. Ask the owner to choose and document the project license before inviting reuse or contributions. Check third-party notices separately.

- **Acceptance** — From a clean clone, a reader can find the next milestone, run the documented checks and prepare a contribution. Public links resolve, no required step depends on private files, and the owner’s licensing decision is visible at the repository root.
- **Why wait** — Preserve useful history and avoid maintaining competing roadmaps. A license requires an explicit owner decision.
- **Trigger** — Before inviting external contributors or when an unaided walkthrough first depends on internal context.

<a id="cs-23"></a>

### CS-23 · Reproducible continuous integration

[Step 1A](../TODO.md#step-1) added the [CI workflow](../.github/workflows/ci.yml). Follow [the repository verification rules](../AGENTS.md) for protocol changes.

- **Acceptance** — A contributor can reproduce each required job locally. A deliberately broken demo transition or failing regression test fails the relevant job. Routine pull request checks need no provider credentials, private fixtures or paid turns.
- **Why wait** — Establish which checks run reproducibly from the public tree before making them required.
- **Trigger** — The first external contribution is planned or differences between local environments repeatedly affect verification.

## 2. Compare across projects

Use manual assignments and matched tasks first. A quota failure tells us a model was unavailable. It gives us no estimate of the quality or cost of switching models.

<a id="cs-13"></a>

### CS-13 · Graduated coordination

The first part is built: any change can be reviewed in the same family, and complex ones need a second review from another vendor (`KV-07`, `KV-11`). Still open is planning by another vendor for high-impact work, and whether today's triggers are the right line between simple and complex.

- **Why wait** — Module count alone may misstate risk. A small change on a sensitive path can have broad consequences. Extra reviewers and different planning assignments need separate evidence.
- **Trigger** — Revisit each boundary only when [Step 4C](../TODO.md#c-compare-review-strategies-at-equal-total-budget) traces and adjudicated journal results repeat across projects and hold up on new tasks. Require enough observations per risk group to bound consequential misses against the predeclared tolerance. Quantify added catches, cost and delay. Require separate matched planning trials before recommending a different planning family.

<a id="cs-09"></a>

### CS-09 · Model selection within a family

Allow different models for planning and execution within one family. Today `[roles]` and `[capabilities.<tag>]` rank families (KV-06, KV-12). Registering two models as separate families would invalidate the independence checks in KV-11 and KV-18.

- **Why wait** — Provider launchers can already select a model. Keep model identity separate from family identity in the trial journal (CS-02). Bus-level hints would require a schema change.
- **Trigger** — Step 4 trial journals joined to `events.jsonl` by run and assignment show cost or quality gaps between models of one family on the same `(capability, kind)`.

<a id="cs-11"></a>

### CS-11 · Cost-aware routing

Rank eligible families within owner-set spending limits using observed quota availability, wait time and cost per accepted fix. Preserve manual overrides and review requirements. See [CS-05](#cs-05) for adaptive family ranking and [CS-09](#cs-09) for model selection within families.

- **Why wait** — Subscription capacity, metered charges and internal worker usage have different units and visibility. Cheaper calls can increase rework.
- **Trigger** — [Step 4](../TODO.md) traces and journal show repeated quota stalls or material spend differences on matched tasks. Revisit when historical replay can compare an alternative with configured rankings under the same budget and quality constraints, including missing quota data.

<a id="cs-24"></a>

### CS-24 · Reproducible case study and comparative results

Use a reconciled real task such as openEHR SDK #776 to show what happened from baseline through the last verified outcome. Include the reproducer, candidate, independent tests, findings and their adjudication, failures, operator interventions, elapsed time and observable costs. Give readers a way to replay the checks without paid agents. Keep autonomous and assisted outcomes distinct.

- **Acceptance** — An independent reader can reproduce the technical claims using only public, shareable inputs. Identify missing evidence and unresolved outcomes. Reserve claims about relative performance for [matched comparisons](../spec/measurements/methodology-v1.md) and include negative results, overruns and cases where simpler approaches win.
- **Why wait** — A single case can demonstrate workflow behavior. Measuring the contribution of provider diversity requires controlled comparisons.
- **Trigger** — A real trial has an adjudicated outcome, reproducible artifacts and owner approval to publish a sanitized account. Revisit comparative claims when matched results exist.

## 3. Investigate recurring interventions

Move the relevant item up if the same problem keeps requiring a person to rescue a run. Distinguish an unavailable owner from a worker that never had permission to start.

<a id="cs-07"></a>

### CS-07 · Planner failover and owner handover

Under KV-01 the family that opens the stimulus owns delegation, settlement, rework and landing. A handover would transfer that authority if the owner became unavailable. Related to CS-03.

- **Why wait** — A human can already escalate a stuck stimulus (KV-20, KV-24). Safe transfer would need to fence the previous owner and model the new transitions in TLA+.
- **Trigger** — Step 4+ `events.jsonl` shows stimuli stalled or escalated because the owner's family went away, or headless triggers arrive (`CS-03`).

<a id="cs-06"></a>

### CS-06 · Operator change cards

Surface changes, shortcuts, judgments and blind spots (`W`, `S`, `J`, `B`) at `kvasir deliver` and `kvasir status` alongside diffs and trace evidence.

- **Why wait** — Use the local change cards to learn which spoken handles help operators spot consequential decisions before adding fields to the CLI or protocol.
- **Trigger** — Step 3 CLI polish or Step 4 trial shows raw `deliver` commit messages/diffs hide worker shortcuts from human/owner review.

<a id="cs-01"></a>

### CS-01 · Intra-family worker coordination

A starter `SKILL.md` could describe solo work, scouts feeding one builder and an independent check, or a worktree DAG. Candidate controls include progress-based `renew` and an inner retry cap of two.

- **Why wait** — Providers already manage their own subagents. Measure where that coordination fails before adding another layer.
- **Trigger** — Step 4+ `events.jsonl` shows internal thrashing, nested retry storms blowing `claim_ttl_s`, or bloated token burn per `slice_loc`.

## 4. Wait for reliable outcomes

Keep routing manual while gathering comparable cases under CS-02. Retries on one task count as attempts, and a shared finding counts once per strategy after confirmation.

<a id="cs-05"></a>

### CS-05 · Adaptive routing and reviewer diversity

Kvasir could [learn which family to use](FORMAL-MODEL.md#learning-which-family-to-use) from past results and [choose reviewers who miss different bugs](FORMAL-MODEL.md#choosing-a-reviewer-with-different-blind-spots). It could also adjust limits only when a metric leaves its normal range. Related ideas are replaying past events on a schedule and removing unused playbooks.

- **Why wait** — Deterministic ranked failover gives us a baseline. Early outcomes are noisy, and confirmed misses require independent adjudication beyond the KV-25 trace.
- **Trigger** — `events.jsonl` accumulates $\ge 50$ settled slices and overlapping reviews with ground-truth `confirmed` labels (Step 4 / Phase 2+).

<a id="cs-12"></a>

### CS-12 · Family pairing optimization

Select an eligible reviewer conditional on the implementer and task type. Compare against a fixed reviewer ranking and retain independence rules.

- **Why wait** — A reviewer who sees weaker implementations has more chances to find defects. Raw catch counts can reward that assignment bias.
- **Trigger** — Meet CS-05's evidence threshold and collect repeated, independently adjudicated comparisons of different reviewers on equivalent candidates across implementers. Revisit when the pairing advantage persists on held-out tasks after accounting for reviewer strength, task mix, misses and review cost.

## 5. Wait for a new use case or bottleneck

These proposals add workflow or storage complexity. Reconsider them when a concrete workload exposes the limitation.

<a id="cs-03"></a>

### CS-03 · Planning handoffs

A read-only `kind = "plan"` with `write_scope = []` and `roles.plan` could produce wave manifests checked mechanically for KV-10 scope conflicts.

- **Why wait** — Under KV-01 the operator can choose the planner by selecting the family that opens the stimulus. A separate planning handoff would add a manifest schema and more TLA+ branches.
- **Trigger** — Headless CI / webhook triggers (`kvasir submit` with no active agent session open) or frequent cross-family re-planning requests.

<a id="cs-04"></a>

### CS-04 · Cross-family exploration

One family proposes hypotheses with `write_scope = []` and `("read", "none")` evidence. A second family uses `verify` to test constraints and look for counterexamples.

- **Why wait** — An operator can already explore and challenge ideas in conversation. Leased handoffs add work to that process.
- **Trigger** — Autonomous greenfield research runs or repeated multi-round stalls where standard builder fixes stay stuck in a local minimum.

<a id="cs-10"></a>

### CS-10 · SQLite-backed bus storage

Replace the JSON state, `events.jsonl` and `txn.json` write-ahead record (GR-21) with a queryable store and one transaction per verb.

- **Why wait** — Protocol 0.1.3, the TLA+ model and trace checks assume the file layout. The current transaction record already supports recovery. Investigate GR-36 separately. A pure-Go SQLite driver for `CGO_ENABLED=0` would also expand the dependency budget in AGENTS.md §5.
- **Trigger** — Step 4+ runs need queries across many stimuli, `events.jsonl` grows large enough that scans hurt (`GR-35`), many concurrent readers contend on `bus.lock`, or crash recovery on the JSON store keeps producing bugs. Needs a spec revision.

<a id="cs-15"></a>

### CS-15 · Opt-in collection of trial summaries

Collect contributor-approved [trial JSONL](../spec/measurements/README.md) in a private destination. Validate submissions, detect duplicate runs and compare matched environments. Keep identity mappings, raw traces and repository evidence on the contributor’s machine.

- **Why wait** — Internal measurements and voluntary file exchange can use the same schema immediately. A service adds access control, consent, retention and deletion obligations.
- **Trigger** — Revisit when the format has been exercised on at least three projects, two external contributors want to participate, manual aggregation has become unreliable or burdensome, and the owner has agreed on access, consent, retention and deletion rules. Keep uploads disabled by default.

<a id="future-worker-options"></a>

### Future worker options

Track three dimensions separately. One developer can run the same family on two machines. Two teammates can use that family on separate seats, each with their own skills, tools and subagents.

| Dimension | What to record | Decision it informs |
|---|---|---|
| Family | Model family, with provider, model and version recorded separately where observable | Review eligibility under KV-11 and KV-18. A new seat, session or model version within a family cannot satisfy a different-family requirement. |
| Principal | The person or service accountable for the worker. Record separately who can authorize project disclosure and worker resource use. | Whose authority covers the assignment and spend. Seat count alone cannot establish independent principals. Stimulus ownership stays with the original family under KV-01. |
| Execution environment | Workstation or isolated runner, available tools and permissions, inference destination and services receiving data | Whether the assignment fits project data and compute limits. A local CLI can still send source to a hosted model. |

For initial experiments, keep one authoritative project bus. The project coordinator records claims, leases and accepted evidence. The stimulus owner retains delegation, settlement and landing authority. Record experimental details in the private trial journal. These proposals add no configuration keys or protocol fields.

<a id="cs-16"></a>

### CS-16 · Local inference

Try a locally hosted model on a bounded task such as test generation. Record the actual family separately from the inference runtime. Compare the same task and acceptance checks on local and hosted models. Measure accepted results, missed defects, rework, elapsed time, hardware use and hosted quota saved. For local-only work, verify where inputs and logs go and prevent automatic fallback to a hosted provider.

- **Why wait** — Lower metered spend can hide hardware costs, setup time and additional review effort. See [CS-09](#cs-09) and [CS-11](#cs-11).
- **Trigger** — A project requires local processing, or repeated quota stalls justify a matched trial on available hardware.

<a id="cs-17"></a>

### CS-17 · Remote workers

Start with two machines under one operator. A worker advertises capabilities, accepts an eligible assignment, checks out the pinned commit in isolation and returns a scoped patch or commit with evidence. Bind results to the project, handoff, round, claim epoch and base commit. Validate scope, ancestry and tests at the coordinator before accepting results. Keep provider credentials on the worker.

- **Why wait** — A disconnected worker can finish after its lease expires and another worker takes over. Test disconnection, reoffer, duplicate delivery and stale results before allowing remote work to affect integration.
- **Trigger** — A recurring task needs tools, compute or authorized provider access available only on another machine. Compare setup, transfer time, recovery and operator effort against a local run.

<a id="cs-25"></a>

### CS-25 · Same-family collaboration across team members

Can a team restricted to one vendor catch more defects or unblock work sooner by inviting a teammate's agents to review a change? Start with an opt-in, read-only review using [CS-17](#cs-17) for remote work and [CS-18](#cs-18) for approvals. Each principal controls their own skills, subagents, credentials and spend under applicable seat and project rules. Share only the approved brief, pinned snapshot and resulting evidence. Keep sessions private and quota separate.

Run this comparison offline. Every implementer needs a possible reviewer from another vendor (KV-06), and a complex change needs its second review from one (KV-11). Two people who use the same vendor can be separate families, but they must declare the same `vendor`. Neither can give the second review of the other's complex changes.

For each candidate, use fresh sessions, the same neutral brief, model version, effort and total budget including subagents. Keep reviewers blind to each other's findings. Rotate participants across tasks.

| Review run | What it tests |
|---|---|
| Implementer's principal and environment, fresh session | Baseline for a second pass |
| Same principal, separate runner with equivalent tools and permissions | Effect of moving execution |
| Different principal, same family, equivalent separate runner | Added value of involving a teammate |
| Repeat with the teammate's specialist skills and subagents | Added value of their local setup |

Where permitted, include a different-family review as a reference. Record unmatched conditions and pseudonymous principal and environment IDs in the private trial journal.

- **Quality** — Adjudicate findings blind to their source. Count additional confirmed consequential defects, false positives and shared misses against known defects or holdouts.
- **Effort and availability** — Record offers, refusals, approval and queue delays, time to usable evidence, interruptions and active minutes for both people, quota stalls and cost per completed review.
- **Why wait** — Isolated local sessions may deliver the same findings with less coordination. Compare against that baseline before proposing any change to review eligibility.
- **Trigger** — A willing single-vendor team sees recurring review delays or gaps in specialist coverage and can authorize a matched trial.

<a id="cs-18"></a>

### CS-18 · Cross-team orchestration with explicit approvals

Pilot a request for independent verification from another team. Before sharing source, claiming work or spending quota, require both approvals against the same assignment.

1. The project owner approves the recipient, pinned revision, minimum source and brief, permitted inference destinations, write scope and evidence that may return.
2. The worker owner approves the role, machine, provider, allowed operations, time and spend limits, and expiry. The receiving team keeps its credentials and private sessions.

Default to denial if either approval is missing, declined, expired or revoked. Require fresh approval for changed scope or destination. On revocation, stop further access and work, reject late results and record what was already shared. Keep a private decision log and measure approval delays, refusals and operator effort.

- **Why wait** — The current bus records `read_scope` without enforcing it. Prepare a minimal approved snapshot and verify access boundaries before any cross-team trial. See [CS-08](#cs-08) and [CS-14](#cs-14).
- **Trigger** — Two teams want to share a specialist or spare capacity and can agree on disclosure, retention, cost and revocation rules for one real review.

<a id="cs-19"></a>

### CS-19 · Peer-to-peer transport between trusted machines

Explore direct, authenticated and encrypted transfers between explicitly paired machines running Claude, Codex, Gemini or locally hosted models. Start with two peers exchanging an approved snapshot and returning a review patch and evidence. Pairing establishes machine identity. Each assignment still needs authorization, including [both approvals](#cs-18) across teams. Keep discovery opt-in, trust non-transitive and peer access revocable.

Use the project bus to arbitrate claims and accept results even when payloads travel directly between peers. If the coordinator is unreachable, peers must wait for it to validate their lease and results before integration. A replicated bus or transfer of owner authority would require a separate design and verification effort.

- **Why wait** — Test offline peers, reconnects, duplicate transfers and revocation in flight. Compare setup time, transfer latency, reliability and data exposure with [coordinator-mediated transfers](#cs-17).
- **Trigger** — Trusted machines need direct exchange because relaying repository data through a third host is prohibited, costly or a measured bottleneck.
