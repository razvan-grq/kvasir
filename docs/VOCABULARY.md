# Kvasir — Neuro, Lean & Systems Vocabulary Backlog (`docs/VOCABULARY.md`)

> **Design background.** Written before or during the first implementation and not kept in step with the code. The [worker playbook](WORKER-PLAYBOOK.md) and the [protocol](../spec/PROTOCOL-V2.md) describe current behavior. See the [documentation index](README.md).

> Living cross-domain design backlog (seeded from `jkscli` `cross-agent/VOCABULARY.md`) mapping biological (`μ_N`), manufacturing/Lean (`μ_L`), and systems (`μ_S`) mechanisms via shared mathematical objects (`docs/FORMAL-MODEL.md` §4.9, §5.1).

- **Author:** `claude` | **Timestamp:** `2026-12-18T21:05+02:00` | **Commit:** `9427ae8` | **Spec-Refs:** *(tooling only)* | **Status:** `open`

## Purpose

Neuroscience (and biology more broadly) is a **design source** for the coordination mechanisms in this process. The **end state** of the operational docs (`PROTOCOL.md`, `ROUTING.md`, `prompts/`, `impulse.py`) is plain systems terms. This file keeps the mapping between the two, so a mechanism's origin stays traceable after its name changes.

Manufacturing (lean / the Toyota Production System) is a second design source, in section L.

## How to judge an entry

1. **Value test:** Does the biological mechanism imply a behavior the process does not have yet? If it only renames an existing pattern (circuit breaker, lease, backoff), mark it `name-only` and move on. The entries worth adopting point to a gap.
2. **Accuracy:** How faithful is the mapping to the biology? A misleading mapping imports the wrong intuition.
3. **Evidence:** The biology below is `[read]`: written from model knowledge, not checked against sources in this session. See *References to check*.

## Columns

| Column | Values |
|---|---|
| ID | `A-nn` audit of terms in use · `B-nn` candidates from biology · `C-nn` candidates from systems · `L-nn` candidates from manufacturing (lean) |
| Accuracy | `exact` · `loose` · `name-only` · `misleading` |
| In process? | `yes` · `partly` · `no` — whether `cross-agent/` already has the behavior |
| Math object (`μ`) | Formal structure in `FORMAL-MODEL.md` §4.9 / §5.1 (`—` when structural/unformalized or `name-only`) |
| Status | `candidate` · `accepted` (adopt the behavior) · `rejected` · `adopted` (optionally `@<sha>`) |

## A. Audit of terms already in use

| ID | Current term | Used for | Biology | Systems term | Math object (`μ`) | Accuracy | Note / implied behavior |
|---|---|---|---|---|---|---|---|
| A-01 | Lobe | One provider's agent team | Anatomical cortical region, densely wired to the others | Agent team · service | Isolated state spaces + narrow channel (`KV-02`) | `loose` | Two specialized halves joined by one main bridge is closer to **hemispheres + corpus callosum** (B-19); `East`/`West` already hint at this |
| A-02 | Synapse | `impulses/` + `BOARD.md` | Point-to-point junction between two neurons | Mailbox (`impulses/`) + blackboard (`BOARD.md`) | Shared state store (`KV-03`) | `loose` | Addressed impulses are synapse-like; the shared board is **stigmergy** (B-18) |
| A-03 | Stimulus | External input that starts work | Sensory input | External event · trigger | External root event (`open`) | `exact` | — |
| A-04 | Impulse | Typed hand-off message | Action potential: all-or-none, carries timing, not content | Message · work item | Typed work-order tuple `h ∈ H` | `loose` | A rich payload is closer to a hormone or neurotransmitter than a spike; fine as a name |
| A-05 | Homeostasis | Rest state after convergence | **Active regulation** toward a setpoint | Quiescence · idle (as used); control loop with setpoint (as named) | Common fixed point (quiescence) / negative feedback `e_{t+1}=(1-gK)e_t+d_t` | `misleading` | Rename the rest state `quiescent`; keep homeostasis for a real setpoint loop, e.g. "open High findings = 0" |
| A-06 | Inhibitory damping | `max_rounds` cap, then escalate | Inhibitory input lowers firing; repeated firing also weakens a synapse (short-term depression) | Bounded retries + escalation | Bounded round horizon `R_max` / geometric decay `u_0 γ^k` | `loose` | A hard cap behaves like a circuit breaker; short-term depression suggests *decaying* effort per round instead of a cliff |
| A-07 | Action-potential threshold | Severity gate (only High/Medium cross) | All-or-none firing once depolarization crosses threshold; **sub-threshold inputs summate** | Severity filter | Leaky integrate-and-fire `v' = ⌊v·leak⌋ + Σw` (`KV-07`) | `exact` | Summation implies a missing behavior: many Lows in one area should add up and cross (B-20) |
| A-08 | Metabolic fuse | Per-turn token/time ceiling | Energy budget; the brain uses ~20% of resting energy | Budget limit · timeout | Hard lease & renewal cap `L_max` (`KV-14`) | `loose` | "Fuse" is electrical. It needs a sensor (B-13), not only a rule |
| A-09 | Consolidation (at rest) | Durable knowledge moved to `spec/`, tests, playbooks | Systems consolidation, hippocampus → neocortex, largely during sleep | Compaction · graduation | Idempotent compaction operator (`§3.3`) | `exact` | Biology runs it on a schedule (B-07); here it runs on demand |
| A-10 | Fast decay | Pruning tactical impulses | Forgetting of unconsolidated memories | TTL · archival | TTL expiry & archival | `loose` | — |
| A-11 | Muscle memory | Distilled playbooks you look up | Procedural memory runs **without** recall | Automation: lint rule, hook, CI check | Executable predicate / invariant guard (`KV-17`..`KV-19`) | `misleading` | A playbook you must read is declarative memory. Real muscle memory is an executable check (B-01) |
| A-12 | Hibernation | Saving a playbook | Seasonal metabolic dormancy (physiology, not memory) | Archive · knowledge-base entry | — | `name-only` | — |
| A-13 | Cue-driven recall | Matching a stimulus to a playbook by `cue` | Retrieval triggered by cues present at encoding | Trigger-matched lookup · index | Keyed index lookup | `exact` | Biological recall is automatic; here it is manual (`impulse.py recall`). Watchers could match cues |
| A-14 | Runaway excitation | Endless cross-lobe loops | Excitotoxicity · seizure | Retry storm · infinite loop | Bistable fixed point (metastability) + Dershowitz–Manna `(N-slice, Ψ)` (`KV-16`, `KV-23`) | `exact` | — |
| A-15 | Bridge subgraph | `cross-agent/` between providers | — | Shared integration layer | — | `name-only` | A graph term, not biology |

## B. Candidates from biology

| ID | Bio term | Mechanism | Systems term | Math object (`μ`) | Implied behavior | In process? | Status |
|---|---|---|---|---|---|---|---|
| B-01 | Procedural vs declarative memory | Skills run without recall; facts must be retrieved | Executable checks vs documentation | Executable predicate / Poka-Yoke Rung 1–2 guard | Every playbook lesson that can be checked becomes a lint rule, hook or test (first case: `= runBlocking` without `: Unit`) | `no` | `candidate` |
| B-02 | Nociception | Damage receptors fire whatever the brain is attending to | Mandatory review by path (CODEOWNERS-style) | Hard gate disjunct `σ ∩ P_risk ≠ ∅` (`KV-07`) | Changes to code tagged `AUTH`/`IO`/`API`/`TRIGGER` always trigger cross-model review, even outside a wave (AUTH-08 slipped through) | `no` | `candidate` |
| B-03 | Sensitization | After a harmful stimulus, responses in that area strengthen for a while | Risk-adaptive thresholds | Reject-fed gate state `v_a += Σw` (`KV-07`) | After a High finding in a domain, the next N changes there get a Tier-3 review | `no` | `candidate` |
| B-04 | Habituation | A repeated harmless stimulus stops triggering a response | Alert deduplication · suppression | Weight decay `w_κ ← (1-η_h)w_κ` (`§4.3`) | Lows already accepted or deferred are not raised again | `partly` | `candidate` |
| B-05 | Reflex arc | The spinal cord responds without involving the brain | Local automatic handling | Synchronous boundary refusal (`KV-17`) | Hooks and CI reject mechanical violations with no agent or owner in the loop | `partly` | `candidate` |
| B-06 | Efference copy (corollary discharge) | A copy of each motor command predicts its effect, separating self-caused from external change | Intent log · change provenance | Scope containment `touched_write ⊆ write_scope` (`KV-10`, `KV-17`) | Agents record intended files and expected effects before editing; resolves "the dirty part is not mine" on `BOARD.md` | `no` | `candidate` |
| B-07 | Sleep replay | The hippocampus replays the day's episodes offline to consolidate them | Scheduled batch job · retrospective | Offline trace replay over `events.jsonl` (`KV-25`) | A nightly job replays `events.jsonl` + `REVIEW.md` and proposes checks or spec changes | `no` | `candidate` |
| B-08 | Complementary learning systems | A fast episodic store slowly trains a stable structured one | Event log compacted into a schema | Two-timescale store (`events.jsonl` → `spec/` & checks) | `cross-agent/` → `spec/` graduation already does this; name it and schedule it (with B-07) | `partly` | `candidate` |
| B-09 | Reconsolidation | A recalled memory becomes editable and is stored again | Revalidate on read · read-repair | Product lattice `Φ × Γ` + `evidence_stale` flag (`KV-09`) | Each playbook recall re-checks it against HEAD, or marks it stale | `no` | `candidate` |
| B-10 | Adaptive immunity | Specific antibodies from past infections | Regression tests from incidents | Add-only reproducer test graduation (`KV-17`, `KV-18`) | Repro tests that graduate into the suite | `yes` | `adopted` |
| B-11 | Thymic selection | T cells that react to the body's own tissue are removed | Validate a check against known-good | Failing-mutation / pre-fix-red post-fix-green check | Every new check must pass on clean code and fail on the bug it targets | `partly` | `candidate` |
| B-12 | Degeneracy | Structurally different elements perform the same function | Design diversity · N-version | Correlated Bernoulli misses `p_i p_j + ρ√(...)` (`§4.8`) | The rationale for two model families as reviewers: keep providers different | `yes` | `candidate` (write down the rationale) |
| B-13 | Interoception | Sensing internal state (energy, fatigue) | Resource telemetry | Resource counter vector `(wall_ms, tokens_in, tokens_out)` (`KV-25`) | Token/quota/time counters per impulse in `events.jsonl`, feeding the budget limit (A-08) | `no` | `candidate` |
| B-14 | Synaptic pruning | Unused connections are removed | Dead-mechanism removal · TTL | Age/usage TTL pruning | Mechanisms unused for N weeks are dropped (playbook recall and hibernation first in line) | `no` | `candidate` |
| B-15 | Hebbian plasticity · LTP | Pathways used together successfully strengthen | Outcome-weighted routing | Delta rule / prediction error `W ← W + η(o - W)` (`§4.6`) | Derive the `PROTOCOL.md` §2 weights from which model found *confirmed* findings per domain | `no` | `candidate` |
| B-16 | Refractory period | A neuron cannot fire again immediately | Cooldown · debounce | Exponential backoff `base · 2^(r-1)` (`KV-15`) | Minimum gap before the same thread is reviewed again | `no` | `candidate` |
| B-17 | Lateral inhibition | Active neurons suppress their neighbours, sharpening contrast | Deduplication · winner-take-all | Tiebreak override order (`KV-18`) | Merge overlapping findings from both reviewers before they reach the owner | `no` | `candidate` |
| B-18 | Stigmergy | Agents coordinate through marks left in a shared environment (termites, ants) | Blackboard pattern | Common fixed point of blackboard transitions (`§3.3`) | Better name for `BOARD.md`'s role (A-02) | `yes` | `candidate` (rename) |
| B-19 | Corpus callosum · lateralization | Two specialized hemispheres share one main bridge | Two teams + integration layer | Split-brain divergence without shared fencing (`KV-13`) | Fits East/West better than "lobes" (A-01). Split-brain studies show each side keeps working without knowing what the other does: the failure mode when `BOARD.md` is stale | `partly` | `candidate` |
| B-20 | Temporal and spatial summation | Many small inputs add up to cross threshold | Aggregated alerting | Leaky integrate-and-fire summation (`KV-07`) | N Lows in one file or spec within a window cross the severity gate (A-07) | `no` | `candidate` |
| B-21 | Neuromodulation | Dopamine, noradrenaline and others change the gain of whole circuits | Global mode flags | Global mode parameter `mode ∈ {cruise, strict, incident}` (`KV-07`) | A "release freeze" mode raises every threshold at once; an "exploration" mode lowers them | `no` | `candidate` |
| B-22 | Allostasis | Regulation that anticipates demand instead of reacting to it | Predictive scaling | Risk/size-triggered gate (`max_unverified_loc/files`, `KV-07`) | Set `max_rounds` and tier from the size and risk of a change, not a fixed default | `no` | `candidate` |
| B-23 | Prediction error | Surprises propagate strongly; expected signals barely do (reward prediction error) | Anomaly detection · expected-vs-actual | Rescorla–Wagner prediction error `o - W(f,c)` + Thompson `Beta(α,β)` (`§4.6`) | Impulses state expected outcomes; only deviations wake the other lobe | `no` | `candidate` |
| B-24 | Working-memory limit · chunking | About 4 chunks held at once; grouping extends it | Context budget · summarization | Bounded kitting scope (`read_scope`, `write_scope`) | Cap each agent's startup reading; summarize `REVIEW.md` instead of loading 1,000+ lines | `partly` | `candidate` |
| B-25 | Glymphatic clearance | Waste cleared mostly during sleep (mechanism still debated) | Scheduled cleanup | Quiescent garbage collection (`prune`) | Run `impulse.py prune` and scratch cleanup inside the nightly job (B-07) | `no` | `candidate` |
| B-26 | Rate-limiting step (pacemaker enzyme) | The slowest irreversible enzyme sets pathway flux; regulation concentrates there (extrapolated from `L-07`) | Bottleneck-gated admission | Min-cut bottleneck capacity `Θ = min_j μ_j` (`§5.1`) | Throttle upstream slice dispatch to match the slowest downstream stage (integration or owner review) | `no` | `candidate` |

## C. Candidates from systems

| ID | Systems term | Bio analog | What the biology adds | Math object (`μ`) | Accuracy | Status |
|---|---|---|---|---|---|---|
| C-01 | Backpressure | Feedback (end-product) inhibition: a pathway's product shuts off its first enzyme | Open findings throttle new feature work automatically | Queue with feedback inhibition `λ_f < μ_f`, Little's law `L = λW` (`KV-12`) | `exact` | `candidate` |
| C-02 | Lease · TTL | Neurotrophic dependence: neurons die by apoptosis unless survival signals keep arriving | Already how claim TTL works; nothing new | Bounded lease `[claimed_at, hard_deadline]` (`KV-14`) | `exact` | `candidate` (name only) |
| C-03 | Quorum | Quorum sensing: bacteria act once a signal's concentration crosses a level | A release requires sign-off from both lobes | Correlated Bernoulli quorum (`§4.8`, `KV-18`) | `exact` | `candidate` |
| C-04 | Trust boundary · input validation | Blood-brain barrier: selective permeability | Vendor isolation (`.claude/`, `.gemini/`) is the membrane; `cross-agent/` is the transporter | Markov blanket / namespace partition (`KV-02`, `KV-05`) | `loose` | `candidate` |
| C-05 | Rate limiting | Refractory period (B-16) | — | Bistable retry load fixed point + `retry_after_s` (`§4.5.3`, `KV-15`) | `loose` | `candidate` |
| C-06 | Leader election | Winner-take-all through lateral inhibition (B-17) | — | Argmax WSJF dispatch (`KV-12`) | `loose` | `candidate` |
| C-07 | Canary | Sentinel species (literally canaries in mines) | Nothing new | — | `name-only` | `rejected` |
| C-08 | Health check | Interoception (B-13) | — | Liveness timer / `expire` transition (`KV-14`) | `loose` | `candidate` |
| C-09 | Write-ahead log | Efference copy (B-06) | The copy predicts the *effect*, not only records the action | Crash-recovery intent cell `pending_head` (`KV-03`, `KV-19`) | `loose` | `candidate` |
| C-10 | Circuit breaker | Seizure-termination mechanisms | Open: worth researching | Bistable reset / drain window `drain_until_ns` (`KV-16`) | `loose` | `candidate` |
| C-11 | Idempotency | — | Deduplicate repeated triggers via `dedupe_key` so duplicate CI/watcher events don't spawn twin worktrees | Idempotent projection on `(stm, dedupe_key)` (`KV-11`) | — | `candidate` |
| C-12 | Dead-letter queue | — | Route poisoned/timed-out handoffs to `dlq/` with diagnostics instead of looping or vanishing | Absorbing quarantine state `dlq` (`KV-15`, `KV-22`) | — | `candidate` |
| C-13 | Fencing tokens | — | Monotonic `claim_epoch` on every claim/takeover so a slow expired agent cannot clobber a newer worker's branch/result | Monotonic fencing token `claim_epoch ∈ ℕ` (`KV-13`, `KV-21`, `KV-22`) | — | `candidate` |
| C-14 | Bulkhead isolation | Compartmentalization / tissue boundaries | Per-family concurrency & quota caps so one wedged/rate-limited family never starves other families | Per-family capacity bulkhead `max_wip` (`KV-12`) | `loose` | `candidate` |
| C-15 | Saga / compensating rollback | — | Keep parallel family worktree slices on isolated branches until all slices pass integration before merging | Partial commutative monoid `(ΔS, ⊕, 0)` + `kvasir/<stm>/integration` `land` (`KV-10`, `KV-19`) | — | `candidate` |

## L. Candidates from manufacturing (lean / Toyota Production System)

- **Author:** `claude` | **Timestamp:** `2026-12-19T00:30+02:00` | **Commit:** *(pre-repo)* | **Status:** `open` | **Evidence:** `[read]`

A multi-family agent setup is a small *software factory*: work moves through stations (split, delegate, build, gate, integrate), and the owner designs the line instead of doing each step. Manufacturing has decades of practice with lines like this, and its mechanisms often map to systems terms more directly than biology does. `In v2?` here means whether `docs/ARCHITECTURE-V2.md` already has the behavior.

| ID | Lean term | Mechanism | Systems term | Cross-ref | Math object (`μ`) | Implied behavior for Kvasir | In v2? | Status |
|---|---|---|---|---|---|---|---|---|
| L-01 | Jidoka (autonomation) | A machine stops itself on an abnormality and restarts only after the cause is fixed | Fail-fast · stop-the-line | A-06, B-05 | Hard refusal / non-advancing red `settle` & `land` (`KV-19`) | A slice whose gate fails halts and is not integrated "with a note"; the Stimulus Owner pauses integration of dependent slices until it is fixed | `partly` (escalate on stall) | `candidate` |
| L-02 | Andon cord | Any worker can stop the line, and the stop is visible to everyone | Stop-the-line signal · incident declaration | B-02, mode `incident` | Universal `halt` -> `incident` transition (`KV-08`) | Any family, not only the Stimulus Owner, can switch a stimulus to `incident` and halt its slices; `kvasir status` shows who pulled it and why | `partly` (modes exist; who may switch is undefined) | `candidate` |
| L-03 | Poka-yoke (mistake-proofing) | A fixture makes the wrong action impossible (*control*) or immediately visible (*warning*) | Blocking hook vs report-only lint · invalid states unrepresentable | B-01, A-11, B-11 | 4-rung constraint hierarchy (Control > Warning > Detection > Rung 0) | `distill` must output a check, and should prefer the control form (blocking hook, type, schema) over the warning form (report-only lint) | `partly` (post-stall learning) | `candidate` |
| L-04 | Kanban · WIP limit | Pull system: work enters a station only when the station has capacity | Bounded queue · admission control · backpressure | C-01, C-14; FORMAL-MODEL §4.5 | Erlang C shared pool + WIP caps + Little's law `L = λW` (`KV-12`) | Cap open slices per stimulus and per family; when a family's queue is full, `delegate` fails over or waits instead of piling up. Little's law (lead time = WIP ÷ throughput) says lead time falls only by cutting WIP or raising throughput | `no` | `candidate` |
| L-05 | Small batches · one-piece flow | Smaller batches shorten cycle time, hide fewer defects and surface problems sooner | Small PRs · trunk-based development | L-06 | EOQ batch-size U-curve `C(b) = S/b + H·b` + `max_unverified_loc` (`§5.1`, `KV-07`) | Cap slice size (files, lines) and split oversized slices before delegating. In jkscli the largest changes (one ~13.5k-line refactor) landed without recorded cross-review | `no` | `candidate` |
| L-06 | SMED (quick changeover) | Cut machine setup time so small batches become economical | Fast environment bootstrap | L-05 | EOQ setup term `S` (`setup_ms` in `KV-25`, `b* = √(S/H)`) | Measure worktree creation + dependency warm-up + context load per slice; if setup dominates, small slices don't pay. Share build caches across worktrees | `no` | `candidate` |
| L-07 | Theory of constraints · drum-buffer-rope | Throughput is set by the bottleneck; release work at its pace ("rope") and keep a buffer in front of it | Bottleneck analysis · rate limiting at the source | C-01, L-04 | Min-cut bottleneck capacity `Θ = min_j μ_j` (`§5.1`, `merge.lock`) | Find the real bottleneck (likely the owner's attention or the Stimulus Owner's integration step) and gate dispatch on its queue. Adding families does not help if integration is the constraint | `no` | `candidate` |
| L-08 | Muda (seven wastes) | Overproduction, waiting, transport, overprocessing, inventory, motion, defects | Pipeline waste | B-14, B-24 | 7-component waste vector over `events.jsonl` (`KV-25`) | Measure each from `events.jsonl`: overproduction = slices never merged; inventory = stale worktrees; waiting = claims idle until TTL; transport = context re-read on each handoff; overprocessing = extra rounds on Lows; motion = agents searching for files; defects = escaped bugs | `no` | `candidate` |
| L-09 | Kitting | Each station receives a pre-assembled kit of exactly the parts it needs | Context packing · self-contained work order | B-24, L-08 (motion) | Pre-declared `(write_scope, read_scope, base_commit)` tuple (`KV-10`, `KV-11`) | Every `delegate` carries a kit: spec IDs, file list, failing test or acceptance check, constraints. The receiving family should not need to search the repo to start | `partly` (handoff has scope σ) | `candidate` |
| L-10 | Genchi genbutsu ("go and see") | Decide from the actual shop floor, not from reports | Direct observation · live evidence | Evidence tags | Product lattice `Φ × Γ` (`reproduced` / `live` > `read`, `KV-09`, `KV-18`) | Behavior claims need `[verified-live]` or `[reproduced]`; the owner periodically reads raw diffs and logs, not only agent summaries | `partly` (evidence tags) | `candidate` |
| L-11 | 5 Whys | Keep asking why until the cause is in the process, not a person | Root-cause analysis · blameless postmortem | B-07 | STPA control-loop & ranked CAPA causal chains (`post-stall-capa`) | Post-stall learning asks "why did the process allow this" until it reaches a check that can be added (L-03), not only "which family erred" | `partly` | `candidate` |
| L-12 | PDCA · kaizen | Every process change is an experiment: plan, do, check, act | Hypothesis-driven process change | A-05, B-14 | Hypothesis test over `events.jsonl` cohorts | Each new Kvasir rule records its hypothesis and metric; after N stimuli it is kept, changed or dropped. Pairs with pruning (B-14) | `no` | `candidate` |
| L-13 | Statistical process control · tampering | Control charts separate common-cause noise from special causes; adjusting after every result ("tampering", Deming's funnel) makes the process worse | Control limits on process metrics · anomaly detection | B-04, B-23; FORMAL-MODEL §4.5 | Shewhart SPC bounds (`p/u-chart`, `I-MR`) & Deming funnel variance bound (`§5.2`) | React to stall rate, lead time or escape rate only when they leave control limits. Reweighting routing after every single outcome is tampering: the same overcorrection as `gK ≥ 2` | `no` | `candidate` |
| L-14 | First-pass yield · rolled throughput yield | Share of units that pass a step without rework; RTY = product of FPY across steps | Change failure rate · rework rate | FORMAL-MODEL §4.6, §4.10 | Serial reliability `RTY = Π FPY_i` (`first_pass` in `KV-25`, `§5.1`) | Track FPY per family and capability at the gate; RTY shows how each added stage compounds rework. Feeds routing weights | `no` | `candidate` |
| L-15 | Independent inspection · holdout acceptance | The inspector is separate from the producer and judges against a standard the producer cannot tune to | Holdout test set · Goodhart guard | B-11, B-12 | Out-of-sample holdout oracle (`holdout_cmd`, `§5.1`, `KV-06`, `KV-19`) | Keep acceptance scenarios the implementing family cannot read; only the Stimulus Owner or a reviewer family runs them. Prior art: `coleam00/skills` `build-dark-factory` keeps a holdout set, a planted-defect set and a ratchet, and refuses full autonomy until a holdout exists `[inspected]`. `strongdm/attractor` does not contain holdouts; StrongDM's "scenarios" are from memory, unverified (`useful-skills.md` §7.4) | `no` | `candidate` |
| L-16 | Heijunka (load leveling) | Level the mix and volume of work over time | Load leveling | C-14, L-04 | — | Nothing beyond bulkheads and WIP limits | — | `candidate` (name only) |
| L-17 | Lights-out ("dark") factory | A plant that runs with no people on the floor | Fully autonomous pipeline | — | — | A framing, not a mechanism: which stages may run without the owner, and which evidence (L-14, L-15) a stage needs before it goes dark | `partly` (autonomous by default) | `candidate` |
| L-18 | Perishable inventory · Cost of Delay (WSJF) | Unfinished work spoils while waiting; when WIP is capped, dispatch the highest cost-of-delay per duration first | Branch-age spoilage · weighted shortest job first | Unmerged worktree branches decay as `main` moves (conflict probability grows super-linearly with age); under WIP cap (`L-04`), prioritize small blocking fixes over giant refactors instead of strict FIFO | Perishable queue + WSJF index `cost_of_delay / duration_est` (`§5.1`, `KV-12`) | `no` | `candidate` |

### L.1 Triangulation: where biology and lean agree

| Mechanism | Biology | Lean | Systems |
|---|---|---|---|
| Lessons become executable checks | B-01 procedural memory | L-03 poka-yoke | Lint rule · hook · test |
| Mandatory halt on risk | B-02 nociception | L-01 jidoka · L-02 andon | Path-triggered review · stop-the-line |
| Throttle on downstream load | C-01 feedback inhibition | L-04 kanban | Backpressure |
| Scheduled reflection | B-07 sleep replay | L-11 5 Whys · L-12 PDCA | Retrospective job |
| Remove what isn't used | B-14 synaptic pruning | L-08 muda · L-12 | Dead-mechanism removal |
| Don't react to noise | B-04 habituation | L-13 SPC | Alert suppression · control limits |
| Independent second check | B-12 degeneracy | L-15 independent inspection | N-version review |

- Two independent sources proposing the same mechanism is weak evidence that it matters. In FORMAL-MODEL §4.9 terms, this adds a third partial map μ_L from lean terms to math objects; each row above is a math object reached from both μ_N and μ_L.
- Lean-only mechanisms with no clear biological match: L-05 batch size, L-06 changeover, L-09 kitting. These are what this section adds.
- Extrapolation the other way: L-07 has a biological match the backlog lacks, the **rate-limiting step** of a metabolic pathway (the slowest enzyme sets pathway flux and is where regulation concentrates). Candidate B-26.

### L.2 Where the analogy breaks

- A factory makes many copies of one design; software makes one copy of many designs. Lean's flow and waste ideas carry over. **Variation reduction (Six Sigma) mostly doesn't**: variation in what gets built is the point. Apply SPC (L-13) to process metrics (lead time, stall rate, escapes), never to the content of the work. Reinertsen's *Principles of Product Development Flow* is the standard treatment of which ideas transfer to design work.
- Factory stations are reliable and deterministic; agent families are not. Independent inspection (L-15) matters more here than in a modern plant, not less.

### L.3 First picks from this section

1. **L-05 + L-06:** small slices, made cheap. Addresses the gap jkscli showed: the largest changes skipped cross-review.
2. **L-15:** holdout acceptance. The guard autonomous delivery needs before any stage runs without the owner.
3. **L-04 + L-07:** WIP limits set by the real bottleneck. Worth deciding before adding a third family.

### L.4 Review Addendum

- **Author:** `antigravity` | **Timestamp:** `2026-12-19T00:38+02:00` | **Commit:** *(pre-repo)* | **Status:** `open` | **Evidence:** `[read]`

- **Added `B-26` and `L-18`:** materialized Claude's reverse-extrapolated `B-26` (rate-limiting enzyme) in Section B, and added `L-18` (branch spoilage + WSJF tie-breaking under `L-04` WIP caps, from Reinertsen).
- **Tightening notes on `L-11`, `L-16`, `L-17`:**
  - `L-11` (5 Whys): preserve the blameless "fix the process via `L-03`" goal, but avoid single-linear-root-cause bias (Dekker / Leveson); agent stalls usually stem from *contributing* causes (e.g., oversized slice + missing kit + weak gate).
  - `L-16` (Heijunka): either `rejected` as `name-only` (like `C-07`) or narrowed strictly to *mix leveling* (preventing tiny urgent slices from starving behind huge refactors — now partly covered by `L-18`).
  - `L-17` (Lights-out factory): treat as an autonomy-ladder framing rather than a mechanism row when migrating into the spec.
- **Formal bridge:** the four new math objects unlocked by Section L (EOQ batch U-curve, serial RTY, min-cut bottleneck throughput, and holdout oracle) are recorded in `docs/FORMAL-MODEL.md` §5.

### L.5 Evidence update and skill references

- **Author:** `claude` | **Timestamp:** `2026-12-19T01:10+02:00` | **Commit:** *(pre-repo)* | **Status:** `open` | **Evidence:** `[inspected]` unless noted

- **`L-15` source corrected.** `strongdm/attractor` (cited in `useful-skills.md` §7.2 as confirming `L-15`) is a DOT-graph pipeline spec; none of its three specs or its README mentions scenarios or holdouts. The verified prior art is `coleam00/skills` `build-dark-factory`.
- **Skills that sharpen Section L rows** (details in `useful-skills.md` §7.4–7.5):

| Row | Skill | What it adds |
|---|---|---|
| `L-03` | `rainmanjam/poka-yoke` | A four-rung ladder, not two: *control* (cannot happen) · *warning* (announces itself) · *detection* (found afterwards) · *rung zero* (docs and reminders). `distill` should state which rung its check reaches |
| `L-04`, `L-07` | `queue-theory/queue-theory`; `pproenca/dot-skills` `theory-of-constraints` | Erlang C pooling: one shared capability queue beats per-family queues when any capable family can take any item. The constraint can be a *policy* (e.g. mandatory cross-family review), not only a resource |
| `L-11` | `Tibsfox/gsd-skill-creator` `rca-classical-methods` + `rca-systems-theoretic` | Agrees with L.4: 5 Whys forces a single causal path and is not reproducible across analysts. For multi-family stalls use STPA/CAST: ask which *control* failed. Its four unsafe control actions (not provided · provided unsafely · wrong time or order · stopped too soon or applied too long) map onto missing claim · wrong slice integrated · stale `claim_epoch` · lease expiry or runaway rounds |
| `L-11`, post-stall `distill` | `anthropics/claude-plugins-official` `root-cause-capa` | Compute patterns in code, never by eye; output ranked candidate causes, each with evidence for, evidence against and the test that would confirm or kill it; align clocks across sources before correlating |
| `L-13` | `RBraga01/Quality-Engineering-Skills` `spc-control-charts` | Chart choice: p- or u-chart for stall and escalation counts (attribute data), I-MR chart for lead times (one value per stimulus) |
| `A-07`, FORMAL-MODEL §2.3 | `rca-classical-methods` (FMEA section) | FMEA's RPN = S×O×D is ordinally unsound (AIAG 2019 replaced it with Action Priority tables). Summing or multiplying severity *ranks* in the gate means little until the weights are calibrated |

## D. Suggested first picks

Ranked by the gaps found in the 2026-12-18 review of `cross-agent/`:

1. **B-02 Nociception:** path-triggered review for security-tagged code. Closes the gap that let AUTH-08 skip cross-model review.
2. **B-01 Procedural memory:** turn checkable playbook lessons into lint rules or tests. First case: `= runBlocking` without `: Unit` (3 instances in `jenkins/src/test`, all currently running only because their last expression is `Unit`).
3. **B-06 Efference copy:** an intent log before edits, so every dirty file has an owner.
4. **B-13 Interoception:** token and time counters per impulse, so the budget limit can actually fire.
5. **B-14 Synaptic pruning:** drop unused mechanisms on a timer.

Renames that carry the most misleading intuition: **A-05** (homeostasis → quiescent) and **A-11** (muscle memory → automation).

## E. Resolved Design Questions *(closed at v0.1 spec freeze)*

- **CLI naming:** `kvasir` uses plain systems English from Day 1 (`open`, `delegate`, `claim`, `renew`, `deliver`, `settle`, `rework`, `land`, `escalate`, `halt`, `resume`, `reset`); no legacy neuro CLI verbs are carried over from `impulse.py`.
- **Provenance separation:** `spec/PROTOCOL-V2.md` contains zero biological/manufacturing narrative (`SPEC-1.4`); design provenance and `μ` mappings live strictly in `docs/VOCABULARY.md` and `docs/GLOSSARY.md`.
- **Stewardship:** Shared append-only across model families and the owner, with explicit provenance headers on every new section.

## References to check

- Action potentials, summation, refractory period: any neuroscience textbook, e.g. Kandel et al., *Principles of Neural Science*.
- Habituation and sensitization: Kandel's *Aplysia* gill-withdrawal work.
- Efference copy: von Holst & Mittelstaedt (1950); Sperry (1950).
- Complementary learning systems: McClelland, McNaughton & O'Reilly (1995).
- Sleep replay: Wilson & McNaughton (1994).
- Reconsolidation: Nader, Schafe & LeDoux (2000).
- Degeneracy: Edelman & Gally (2001).
- Hebbian learning: Hebb (1949); LTP: Bliss & Lømo (1973).
- Reward prediction error: Schultz, Dayan & Montague (1997).
- Working-memory capacity: Cowan (2001).
- Allostasis: Sterling & Eyer (1988).
- Stigmergy: Grassé (1959).
- Glymphatic system: Xie et al. (2013); later work disputes parts of it.

Lean (section L):

- Toyota Production System, jidoka, kanban: Ohno, *Toyota Production System: Beyond Large-Scale Production* (1978; English 1988).
- Poka-yoke and source inspection: Shingo, *Zero Quality Control* (1986).
- Little's law: Little (1961).
- Theory of constraints: Goldratt & Cox, *The Goal* (1984).
- Control charts: Shewhart (1931). Tampering and the funnel experiment: Deming, *The New Economics* (1993).
- Flow in design work: Reinertsen, *The Principles of Product Development Flow* (2009).
- Lean in software: Poppendieck & Poppendieck, *Lean Software Development* (2003); Forsgren, Humble & Kim, *Accelerate* (2018).
- Software factories, historical: Cusumano, *Japan's Software Factories* (1991).
