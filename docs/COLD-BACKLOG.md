# Kvasir cold backlog

**All 15 ideas remain parked outside v0.1.** Priority reflects what we can learn from the next runs, how much a failure would cost the operator and how much evidence a decision needs. IDs stay stable. The [active plan](../TODO.md) governs implementation.

| Priority | When to revisit | Ideas in suggested order |
|---|---|---|
| [1](#1-watch-the-next-runs) | Watch the next runs | [CS-14 Permissions](#cs-14), [CS-02 Comparable evaluations](#cs-02), [CS-08 Brief fidelity](#cs-08) |
| [2](#2-compare-across-projects) | Compare equivalent work across projects | [CS-13 Review intensity](#cs-13), [CS-09 Model choice](#cs-09), [CS-11 Cost and quota](#cs-11) |
| [3](#3-investigate-recurring-interventions) | Investigate recurring interventions | [CS-07 Owner handover](#cs-07), [CS-06 Operator summaries](#cs-06), [CS-01 Subagent coordination](#cs-01) |
| [4](#4-wait-for-reliable-outcomes) | Wait for enough adjudicated outcomes | [CS-05 Adaptive routing](#cs-05), [CS-12 Family pairing](#cs-12) |
| [5](#5-wait-for-a-new-use-case-or-bottleneck) | Wait for a new use case or bottleneck | [CS-03 Planning handoffs](#cs-03), [CS-04 Exploration](#cs-04), [CS-10 SQLite](#cs-10), [CS-15 Trial collection](#cs-15) |

Revisit an item only when its trigger appears in real [Step 4 runs](../TODO.md#b-measure-repeated-runs-across-projects) or later. Pair `events.jsonl` with the trial journal. Record failures before delegation in the journal even when no bus trace exists. Keep protocol 0.1.2 and the event schema frozen. Any proposal that changes either needs a separate owner decision.

## 1. Watch the next runs

LF-001 and LF-002 both stopped before delegation. Start by measuring what it takes to get work moving. Once work lands, compare independent tasks and check that passing tests actually cover the brief.

<a id="cs-14"></a>

### CS-14 · Project-specific permission discovery and preflight

A possible `kvasir preflight` would test required operations by project, role and provider in a disposable worktree, verify actual effects and propose narrowly scoped grants for operator approval. Never expand permissions automatically.

- **Why wait** — LF-001 and LF-002 stopped before delegation on a single fixture. Provider defaults, quota and host restrictions can look like missing project permissions.
- **Trigger** — Revisit if Step 4 trial journals and corresponding `events.jsonl` traces show recurring permission failures or repeated manual setup across projects. Include pre-delegation failures in the journal even when no trace exists. Compare affected operations, recovery, operator decisions and hands-on minutes across the next runs.

<a id="cs-02"></a>

### CS-02 · Comparable family evaluations

A possible `kvasir bench` would run the same slice in twin worktrees at an identical `base_commit`. Planted defects could measure verification precision and correlated misses ($\rho_{ij}$). Record model identity in the journal for now. A future `model_id` event field would require a schema revision.

- **Why wait** — First exercise the Go bus, worktree runner and holdout checks. The manually coordinated S4-001 review covers one task. The original estimate of roughly 40–60 slices for passive Beta intervals depends on the outcomes observed.
- **Trigger** — Before enabling Wave C adaptive routing (`FORMAL-MODEL.md §4.6`, `§4.8`), or when choosing default `[roles]` rankings across 3+ families.

<a id="cs-08"></a>

### CS-08 · Binding a brief to a handoff

An immutable brief reference pinned at `delegate` could give `verify` and `tiebreak` an explicit contract. The bus currently checks write scope, ancestry (KV-17), evidence (KV-09) and integration (KV-19). It records `read_scope` without enforcing it. Reviewers judge intent under KV-18.

- **Why wait** — Step 3.5 already supplies adapter-owned briefs outside the bus. Measure how often intent is lost and who can check it before proposing an optional protocol field or automated acceptance checks.
- **Trigger** — Step 4 runs show slices that settle green yet miss what the owner asked for, or reviewers disagreeing about what was asked.

## 2. Compare across projects

Use manual assignments and matched tasks first. A quota failure tells us a model was unavailable. It gives us no estimate of the quality or cost of switching models.

<a id="cs-13"></a>

### CS-13 · Graduated coordination

Test internal review for routine work, independent cross-family verification for complex changes and cross-family planning plus review for high-impact work. Preserve mandatory KV-11 and KV-18 requirements.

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

- **Why wait** — Use the local change cards in `notes/CHANGE-CARDS.md` to learn which spoken handles help operators spot consequential decisions before adding fields to the CLI or protocol.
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

Wave C could use Beta/Thompson sampling and delta-rule updates for routing, correlated misses for reviewer selection (`FORMAL-MODEL.md` §§4.6 and 4.8), and statistical process control for thresholds and WIP. Related ideas include scheduled `dream` replay and automated playbook pruning.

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

- **Why wait** — Protocol 0.1.2, the TLA+ model and trace checks assume the file layout. The current transaction record already supports recovery. Investigate GR-36 separately. A pure-Go SQLite driver for `CGO_ENABLED=0` would also expand the dependency budget in AGENTS.md §5.
- **Trigger** — Step 4+ runs need queries across many stimuli, `events.jsonl` grows large enough that scans hurt (`GR-35`), many concurrent readers contend on `bus.lock`, or crash recovery on the JSON store keeps producing bugs. Needs a spec revision.

<a id="cs-15"></a>

### CS-15 · Opt-in collection of trial summaries

Collect contributor-approved [trial JSONL](../spec/measurements/README.md) in a private destination. Validate submissions, detect duplicate runs and compare matched environments. Keep identity mappings, raw traces and repository evidence on the contributor’s machine.

- **Why wait** — Internal measurements and voluntary file exchange can use the same schema immediately. A service adds access control, consent, retention and deletion obligations.
- **Trigger** — Revisit when the format has been exercised on at least three projects, two external contributors want to participate, manual aggregation has become unreliable or burdensome, and the owner has agreed on access, consent, retention and deletion rules. Keep uploads disabled by default.
