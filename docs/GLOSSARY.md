# Kvasir — Plain-English Glossary for Humans

> A no-jargon decoder ring for every distributed-systems, formal-verification, math, queueing, safety-engineering, manufacturing (Lean/TPS), and biology term used across [`spec/PROTOCOL-V2.md`](../spec/PROTOCOL-V2.md) and [`docs/`](./).

---

## The 30-Second Mental Picture

Imagine a small software workshop staffed by **2 or 3 independent specialist teams** (Claude, Gemini/Antigravity, Codex). You hand a request (**Stimulus**) to whichever team is in front of you; that team becomes the **Stimulus Owner**. Instead of everyone editing the same folder or arguing back-and-forth after every 10 lines of code, each request covers one bounded change (its **Slice**), bigger jobs become several requests, and the Stimulus Owner posts work orders (**Handoffs**) onto a shared ticket board (**Capability Pool**), and lets each team build in its own sandboxed branch (**Git Worktree**) under a timed rental ticket (**Lease** + **Epoch**). Only risky code or genuine disagreements trigger a second team's inspection (using hidden **Holdout** tests the builder never saw), and only the Stimulus Owner merges finished branches back to `main`.

---

## 1. Kvasir Core Building Blocks

- **Family (Model Family):** One independent AI stack/vendor (e.g., `claude`, `gemini`, `codex`, `local`) with its own private memory folder (`.claude/`, `.gemini/`) and internal subagents. Families never peek into each other's private folders (`KV-02`).
- **Gateway vs. Tier 1 / Tier 2 / Tier 3 Workers:**
  - **Gateway:** A lightweight "dispatcher" session for a family that watches the Kvasir bus and routes tasks without bloating its context window with 50 source files.
  - **Tiers 1 / 2 / 3:** Cost and reasoning gears *inside* a family—**Tier 1** (fast/cheap: watching, grepping, mechanical checks), **Tier 2** (daily builder: coding and running tests), **Tier 3** (heavy reasoning: architecture, security review, untangling hard stalls). Each family names the model and reasoning effort behind each tier in `kvasir.toml` (`[families.<id>.tiers]`, see [WORKER-PLAYBOOK §5](WORKER-PLAYBOOK.md#model-and-effort-per-tier)).
- **Stimulus (`stm`, `STM-0001`) & Stimulus Owner (`KV-01`):**
  - **Stimulus:** The external event that kicks off work—a prompt from you, a failing CI run, or a bug report.
  - **Stimulus Owner:** Whichever family received that stimulus. Any family can be the front door, and only that stimulus's owner may delegate its work, order rework, or land it on `target_branch`.
- **Slice & Handoff (`HND-0001`):**
  - **Slice:** One bounded chunk of work touching an explicit list of files. Each stimulus has exactly one.
  - **Handoff:** The JSON work-order ticket in `.kvasir/handoffs/` tracking a slice. Every handoff has one of three jobs (`kind`): `implement` (write code/tests), `verify` (independent review), or `tiebreak` (third opinion when builder and reviewer disagree).
- **Capability & Ranked Failover (`prefer_family`, `KV-12`):** Routing tasks by *skill tag* (e.g., `wide-refactor`, `adversarial-audit`, `spec-design`) rather than hardcoding one vendor. `kvasir.toml` maps each capability to an ordered backup roster (`["claude", "codex", "gemini"]`): if #1 is busy or offline, #2 can take it automatically. `prefer_family` is an optional soft hint saying "give this family first crack if it has capacity."
- **Git Worktree (`KV-05`):** A standard Git feature that checks out a branch into a separate folder on disk while sharing the same `.git` history. It lets three AI families edit code and run compilers simultaneously on one laptop without overwriting each other's uncommitted files.
- **Operating Modes (`cruise`, `strict`, `incident` — `KV-07`):** Global caution levels for the bus:
  - **`cruise`:** Everyday mode—autonomous merge once tests pass, unless the `KV-07` gate requires cross-family review. It fires when a slice touches `kvasir.toml` or `risk_paths`, contains a binary file, is a rework round, exceeds the gate's file or line limit, or when accumulated findings reach the gate threshold.
  - **`strict`:** High-scrutiny mode (e.g., release week)—*every* implementation slice requires another family's `verify` sign-off.
  - **`incident`:** Emergency freeze—blocks new task dispatch and merges until you inspect the problem and run `resume`.
- **Check Graduation / Distillation (`KV-20`):** Turning the lesson from an escalation or bug into an executable test, linter check, or spec rule so the system permanently blocks that mistake in the future (rather than writing another "please don't do X" note).
- **Quiescence (Fixed Point):** The bus at complete rest—zero `ready` or `claimed` handoffs in flight, and running another tick changes nothing. Safe window for cleanup and archival (`prune`).

---

## 2. Distributed Systems, Leases, Locks & Concurrency

- **Epoch / Fencing Token (`claim_epoch`, `KV-13`, `KV-22`):** A counter (`1`, `2`, `3`, ...) that ticks up by `+1` every single time a handoff is claimed.
  - *Why it matters (the "zombie worker" problem):* Suppose Family A claims a task (`claim_epoch = 1`) and hangs on a slow network call for 45 minutes. Its timer expires, so the bus re-offers the task to Family B (`claim_epoch = 2`). Five minutes later, Family A suddenly unfreezes and tries to submit its stale code (`deliver` with `claim_epoch = 1`). Because `1 != 2`, the bus immediately rejects A's write. Without epochs, slow zombies silently clobber newer work.
- **Lease, TTL (`claim_ttl_s`), `renew`, and Hard Lease Cap (`L_max` / `lease_cap_s`, `KV-14`):**
  - **Lease / TTL (Time-To-Live):** Renting a task on a countdown timer (e.g., 30 minutes) instead of locking it forever. If an agent crashes, the lease expires (`expire`) and the task returns to the pool.
  - **`renew`:** Sending an "I'm still alive and working" pulse to extend the timer.
  - **`L_max` (`lease_cap_s`) & `max_renewals`:** The hard ceiling on total rental time (e.g., 2 hours max). Prevents a stuck script that keeps calling `renew` in a loop from hoarding a task forever.
- **Monotonic Sequence (`seq`) vs. Clamped Wall-Clock Time (`KV-04`):** Different processes or tools can have slightly mismatched timestamps (*clock skew*), and Go's in-process monotonic timer is stripped whenever timestamps are saved to JSON across separate CLI calls. Instead of relying on clocks for correctness, **safety never depends on time**: the bus orders every event with a deli-counter integer `seq = 1, 2, 3, ...` and fences writes with `claim_epoch` under `bus.lock`. Timers (`expire`, backoff, drain) use UTC nanoseconds clamped so they never step backward (`bus_now_ns = max(utc_now_ns, bus.last_now_ns)`), driving liveness only.
- **Compare-And-Swap (`CAS`) vs. Mutex (`KV-19`):**
  - **Mutex (Pessimistic Lock):** Locking the door *before* starting a long job so nobody else can enter until you finish. Safe, but blocks everyone else.
  - **CAS (Optimistic Check):** Working without holding a lock, then updating at the final microsecond with the rule: *"Move `main` from commit `X` to `Y` **only if** `main` is still at `X` right now."* Fast when collisions are rare, though if another stimulus moved `main` to `Z` mid-test, you have to re-run integration on `Z`.
- **Atomic File Write (`temp` $\to$ `fsync` $\to$ `rename`) & `bus.lock` (`KV-03`):**
  - **Atomic write:** If power dies halfway through overwriting `bus.json`, you get half a JSON file and a broken bus. Writing to a hidden temp file in the same folder, forcing the OS to flush bytes to disk (`fsync`), and calling `rename` swaps the old file for the new file instantaneously—readers see either 100% of the old file or 100% of the new file, never garbage.
  - **`bus.lock` (`flock`):** An OS kernel file lock (the "talking stick") held for less than a millisecond during JSON updates and `events.jsonl` appends so concurrent CLI calls never corrupt state.
- **`CGO_ENABLED=0` (`KV-03`):** Building the Go CLI as a 100% pure-Go static binary with zero C compiler dependencies—meaning one machine can cross-compile a single drag-and-drop executable for macOS and Linux in seconds (and why v0.1 avoids C-backed SQLite).
- **Idempotency & `dedupe_key` (`KV-11`):** Making duplicate calls harmless. If a watcher hiccups and fires the same `delegate` command twice with `dedupe_key = "auth-slice-1"`, the bus recognizes the key and returns the existing handoff instead of spawning twin worktrees.
- **Dead-Letter Queue (`DLQ`, `KV-15`):** The quarantine folder (`.kvasir/dlq/`) for "poisoned" tasks. Once a handoff burns through its retry cap (`max_reoffers`) or every capable family has failed on it, the bus parks it in `dlq/` with full error details rather than looping endlessly.
- **Backpressure & Bulkhead Isolation (`KV-12`):**
  - **Backpressure:** Stopping upstream producers from delegating more tasks when downstream queues are full.
  - **Bulkhead:** Named after watertight compartments in a ship's hull—giving each family its own `max_wip` and token cap so one rate-limited or wedged vendor never drags down the rest of the bus.
- **Retry Storm, Metastable Failure & `reset` / `drain` (`KV-16`):**
  - **Retry storm:** Timeouts trigger retries, adding extra traffic that causes *more* timeouts.
  - **Metastable failure:** A vicious self-sustaining overload state. Even *after* the original cause disappears (e.g., an API outage recovers), the system stays wedged forever because agents spend all their time timing out and re-offering each other's backlogged tasks—like a highway traffic jam still crawling hours after an accident was cleared.
  - **`reset` / `drain`:** The circuit-breaker fix: stop all new claims and re-offers for one full TTL period (`drain_until_ns`) so in-flight work finishes or expires cleanly, resetting the bus back to its healthy state.
- **Exponential Backoff & Thundering Herd (`KV-15`):**
  - **Exponential backoff:** Doubling the wait after each failed attempt (`5s`, `10s`, `20s`, `40s`...). Kvasir v0.1 uses **deterministic** exponential backoff (floored by optional `retry_after_s` on rate-limit `release`) so single-bus state transitions and simulation tests reproduce deterministically.
  - **Thundering herd & Jitter:** In large multi-node clusters, 100 expired tasks retrying at `t = 10.000s` slam a server together unless random offsets (*jitter*) spread them out; on Kvasir's local bus, staggered watcher wake windows (`wake_grace_s` from `resumed_at_ns` / `drain_until_ns`) prevent simultaneous wake storms without adding randomness to protocol guards.
- **ABA Problem & Lost Wakeup:**
  - **ABA:** Checking a state (`ready`), pausing while it changes `ready -> claimed -> ready`, and assuming nothing happened in between. Monotonic `claim_epoch` defeats ABA because the counter never goes backward.
  - **Lost wakeup:** A task becomes `ready` in the split-second gap before a watcher goes to sleep, leaving the watcher snoring while work sits uncollected.
- **One-Step Land (`KV-05`, `KV-19`):** While holding `merge.lock`, `land` merges the reviewed slice onto the current head of `target_branch`, runs the checks on that merge and publishes exactly the commit that passed. A conflict or failed check changes nothing on the target and sends the slice back for rework. Landings run one at a time, so each is tested together with everything that landed before it.

---

## 3. Formal Verification, Math & Logic

- **Normative vs. Non-Normative & RFC 2119 (`MUST`, `MUST NOT`, `SHOULD`, `MAY`):**
  - **Normative:** Binding rules an implementation is tested against (`KV-01`..`KV-25` in `spec/PROTOCOL-V2.md`). **Non-normative:** Operational boundaries, threat-model limits, deferred ideas, and background context (`docs/PROTOCOL-NOTES.md`, `docs/COLD-BACKLOG.md`).
  - **RFC 2119:** Standard engineering contract words: `MUST` / `MUST NOT` = non-negotiable hard requirement; `SHOULD` = strong default unless a specific exception applies; `MAY` = optional (deliberately avoided in strict specs so two implementations don't diverge).
- **EARS (Easy Approach to Requirements Syntax):** A crisp template from safety-critical engineering for writing testable specs without mushy prose (*"While `<state>`, when `<trigger>`, the system `MUST` `<response>`"*).
- **TLA+ & TLC Model Checking:**
  - **TLA+:** A mathematical blueprint language created by Leslie Lamport for specifying concurrent state machines (like Kvasir's claim/lease/epoch protocol) before writing code.
  - **TLC:** The automated model checker for TLA+. While a unit test checks *one* timeline you thought of, TLC explores *every possible interleaving* of crashes, lease expirations, stale deliveries, and concurrent claims across millions of states to prove no corner case violates your rules.
- **Safety vs. Liveness & Weak Fairness (`L1`, `L2`, $\Box$, $\Diamond$ — `KV-21`..`KV-24`):**
  - **Safety (*"nothing bad ever happens"*):** Two families never hold the same claim simultaneously (`KV-21`); a stale epoch never overwrites state (`KV-22`).
  - **Liveness (*"something good eventually happens"*):** No `ready` task sits stranded forever (**L1**), and every stimulus eventually finishes as `settled` or `escalated` (**L2**). *(Why you need both: a program that immediately halts and does nothing is 100% "safe", because it never corrupts data—liveness proves it actually makes progress!)*
  - **Temporal logic symbols:** $\Box P$ means *"Always $P$"* (true in every reachable state); $\Diamond P$ means *"Eventually $P$"* (becomes true at some future step); $\Box(A \Rightarrow \Diamond B)$ means *"Whenever $A$ happens, $B$ is guaranteed to follow eventually."*
  - **Weak Fairness:** The common-sense liveness assumption that if a valid step (like `claim` or `expire`) stays continuously possible, the system will eventually run it rather than ignoring it forever.
- **Failing Mutations (Mutation Verification) & Thymic Selection:**
  - **Failing mutations:** Testing the tests! In Step 2 (TLA+), we intentionally break one rule at a time (e.g., delete the `claim_epoch` check on `deliver`) and verify TLC screams with a counterexample. If a safety check still passes when you break the guard, your check had a hole.
  - **Thymic selection (`KV-20`):** Borrowed from immunology (where immune cells are tested before release): any newly graduated regression test/lint rule must **fail** on the buggy commit and **pass** on the fixed commit before entering CI.
- **Property-Based Testing (PBT / `rapid`), Fuzzing (`testing.F`), Shrinking & DST:**
  - **PBT & Fuzzing:** Instead of testing 3 hand-written examples, an automated generator bombards your Go functions with thousands of randomized inputs and action sequences to hunt for invariant violations.
  - **Shrinking:** When a 40-step random test fails, the PBT tool automatically strips away irrelevant steps until it hands you a tiny 3-step reproduction.
  - **DST (Deterministic Simulation Testing / TigerStyle):** Running the real bus logic against a simulated clock and seeded fault-injector so nasty timing bugs reproduce 100% deterministically from one seed integer.
- **Trace Conformance (`KV-25`):** Feeding a real `events.jsonl` file from an actual coding session into a validator that checks every line against §4's state-transition table, catching spec/code drift immediately.
- **Alloy, Z3 (SMT), and Lean 4:** Neighboring verification tools considered during design:
  - **Alloy:** Lightweight relational model finder—great for checking static structure graphs (like scope overlaps).
  - **Z3 (SMT solver):** Automated constraint solver for checking logical equations.
  - **Lean 4:** Full mathematical proof assistant for proving theorems over unbounded $N$ by hand/tactics (heavier than TLC's push-button checking).
- **Bernstein's Conditions & Scope Over-Approximation (`R_i`, `W_i` — `KV-10`):** Published by Arthur Bernstein in 1966—the exact three set rules guaranteeing two tasks (`i` and `j`) can run in parallel without interfering:
  1. **No write-write collision:** $W_i \cap W_j = \emptyset$ (they don't edit the same files).
  2. **No write-read collision (either direction):** $W_i \cap R_j = \emptyset$ and $R_i \cap W_j = \emptyset$ (neither edits a file the other relies on reading).
  - **Over-approximation:** Listing broad folders in `read_scope` "just to be safe." Safe, but if every slice claims it reads `internal/types/*`, any slice editing one file there forces all other slices to wait in line (*false serialization*) instead of running in parallel.
- **Partial Commutative Monoid, Separation Algebra & Frame Property ($\oplus$):**
  - **Commutative monoid:** Anything you can combine ($\oplus$) where order doesn't matter ($A \oplus B = B \oplus A$), grouping doesn't matter, and combining with an empty diff ($\mathbf{0}$) changes nothing.
  - **Partial / Separation algebra:** "Partial" simply means $\delta_1 \oplus \delta_2$ is only valid when the two patches touch separate files.
  - **Frame property:** The engineering win: if Slice 1 passed its local tests, and Slice 2 doesn't touch any file Slice 1 or its tests read, merging Slice 2 cannot invalidate Slice 1's test result.
- **Product Lattice ($\Phi \times \Gamma$), Partial Order, Meet ($\sqcap$), and Join ($\sqcup$ — `KV-09`):**
  - **Why a 2D Product Lattice:** Proof quality has two independent dimensions: **Fidelity** (*how real was the observation?* `none < read < reproduced < live`) and **Permanence** (*what keeps it true tomorrow?* `none < manual < automated < runtime`). A one-off manual curl against prod (`live, none`) and a mocked CI unit test (`reproduced, automated`) can't be ranked on a single 1D line—neither beats the other on *both* axes (*partial order*). Pairing them as `(fidelity, permanence)` prevents mistaking a manual live check for permanent regression coverage, or a mocked test for real server proof.
  - **Meet ($\sqcap$):** Component-wise minimum—when claim C depends on `A AND B`, its evidence is only as strong as the weaker half on each axis.
  - **Join ($\sqcup$):** Component-wise maximum—combining a live check (`live, none`) with a permanent unit test (`reproduced, automated`) yields `(live, automated)`.
- **Lyapunov Potential ($V(h)$), Lexicographic Order ($<_{\text{lex}}$), and Dershowitz–Manna Multiset Order ($\Psi$ — `KV-23`):**
  - **Lyapunov potential:** A "remaining energy / altitude" score proved to drop strictly on every valid move and bounded at `0`, making infinite loops mathematically impossible.
  - **Lexicographic order ($<_{\text{lex}}$):** Odometer/dictionary comparison across a tuple `(rounds_left, stage_left, child_budget, reoffers_left, phase, renewals_left)`. Moving from Round 1 to Round 2 (`rounds_left: 2 -> 1`) strictly decreases the odometer even when `reoffers_left` and `renewals_left` reset back to full for the new round.
  - **Dershowitz–Manna multiset ordering ($\Psi$):** Extends that odometer proof to a *bag of tasks that can spawn child tasks* (like `implement` spawning `verify` and `tiebreak`). Rule: you can replace one parent coin in the bag with multiple child coins as long as *every* resulting coin has a strictly smaller odometer value than the original parent—guaranteeing the whole bag eventually empties out!
- **Chromatic Number ($\chi(G)$) & Greedy Graph Coloring (DSATUR):** If you draw a dot for each slice and connect any two slices whose files overlap, coloring the dots so connected neighbors never share a color partitions the work into conflict-free parallel waves (`Blue = Wave 1`, `Red = Wave 2`). $\chi(G)$ is the smallest possible number of waves; **DSATUR** is a fast heuristic that finds a near-optimal wave schedule instantly.
- **Domain Partial Maps ($\mu_N, \mu_S, \mu_L$) & Functors (`FORMAL-MODEL.md` §4.9):** Our anti-hand-waving rule for analogies: a biological or factory metaphor only counts as `exact` if it maps to the **exact same mathematical equation** ($\mu$) as the software mechanism.

---

## 4. Queueing Theory, Flow & Scheduling

- **Erlang C Pooling & Work-Conserving Dispatch (`KV-12`):**
  - **Erlang C pooling:** Queueing math proving that **one shared queue feeding $c$ workers** drastically outperforms $c$ separate per-worker inboxes. With separate inboxes, a slice addressed to Claude sits waiting behind a long job even while Gemini is 100% idle; with one shared capability pool, any free capable family can pull waiting work.
  - **Work-conserving vs. Affinity Grace Window (`prefer_grace_ms`):** A *work-conserving* scheduler never lets an eligible idle worker sit empty-handed while work is waiting. The trade-off: if #2 polls a split-second before your preferred #1 wakes up, #2 grabs the ticket—unless you hold the ticket in reserve for a brief *affinity grace window* or check #1's live *watcher heartbeat*.
- **WIP (Work in Progress) Cap & Little's Law ($L = \lambda W$ — `KV-12`):**
  - **WIP:** Count of active, unfinished slices (`ready`, `claimed`, `delivered`).
  - **Little's Law:** $\text{Average Cycle Time } (W) = \text{WIP } (L) \div \text{Completion Rate } (\lambda)$. Doubling the number of open branches without doubling integration speed simply doubles how long every branch sits unmerged!
- **Kingman's Formula:** Shows that queue wait time scales with $\frac{\rho}{1 - \rho} \times \text{variability} \times \text{task duration}$, where $\rho$ is utilization (% busy). Pushing agents from 75% busy to 95% busy explodes wait times by **$6\times$**, and wildly uneven slice sizes multiply that wait even further.
- **Branch Spoilage, Cost of Delay (CoD), and WSJF (`KV-12`):**
  - **Branch spoilage:** Unmerged git worktree branches go stale like open milk—every commit landing on `main` increases merge-conflict risk super-linearly.
  - **Cost of Delay (`cost_of_delay`):** How much pain/blocking each hour of waiting causes.
  - **WSJF (Weighted Shortest Job First = `cost_of_delay / duration_est`):** Instead of naive first-in-first-out (where a 5-minute CI hotfix waits behind a 2-hour refactor), dispatch whichever waiting task delivers the highest urgency-cleared per minute spent.
- **EOQ (Economic Order Quantity / Batch-Size U-Curve):** Total overhead per line of code is U-shaped: slices that are **too big** hide bugs and fail review; slices that are **too tiny** drown in per-slice setup cost (`setup_ms`: creating worktrees, loading context, compiling). Making setup cheaper shifts the sweet spot toward smaller, safer slices.
- **FPY (First-Pass Yield, `first_pass`) & RTY (Rolled Throughput Yield):**
  - **FPY:** Share of slices that settle cleanly on `round == 1` with zero rework.
  - **RTY:** Product of FPY across every step in a chain ($\text{FPY}_1 \times \text{FPY}_2 \times \dots$). Shows why adding extra mandatory handoff stages hurts unless each stage has high first-pass quality.

---

## 5. Safety Engineering, Control Theory & Manufacturing (Lean / TPS)

- **STPA (Systems-Theoretic Process Analysis), STAMP & CAST:**
  - Created by MIT's Nancy Leveson for spacecraft, aviation, and medical devices. Classic post-mortems look for a "broken part"; **STAMP/STPA** recognizes that modern accidents happen when *working* components interact unsafely because a **control loop** had an out-of-date picture of reality (like a stale blackboard or expired lease).
  - STPA systematically hunts for **4 Unsafe Control Actions (UCAs)** on every command verb:
    1. **Not provided:** Needed action never happens (a `ready` handoff is never claimed $\to$ checked by liveness `L1`).
    2. **Provided when unsafe:** Action runs when guards aren't met (merging an unverified `risk_paths` slice $\to$ blocked by `KV-18`/`KV-19`).
    3. **Wrong time or wrong order:** Action arrives too late or out of sequence (zombie worker delivers on old `claim_epoch` $\to$ blocked by `KV-13`).
    4. **Stopped too soon or applied too long:** Lease expires mid-task, or worker renews forever ($\to$ bounded by `L_max` in `KV-14`).
  - **CAST** is STPA's sister method for investigating an incident *after* it happens—identifying which control constraint failed rather than pinning blame on one agent.
- **FMEA & RPN (Failure Mode and Effects Analysis / Risk Priority Number):**
  - **FMEA:** Cataloging potential failure modes and rating Severity ($S$), Occurrence ($O$), and Detection difficulty ($D$) from 1 to 10.
  - **Why `RPN = S × O × D` is defective:** Multiplying ordinal 1–10 rank labels is mathematically invalid (a rare catastrophic auth bypass `10 × 1 × 3 = 30` scores lower than a frequent cosmetic nit `2 × 5 × 4 = 40`). That is why Kvasir treats `risk_paths` (`KV-07`) as a **hard disqualifier/trigger**, never a low weight that can be averaged away!
- **CAPA / 8D & 5 Whys:**
  - **CAPA (Corrective and Preventive Action) / 8D:** Manufacturing incident discipline: verify clocks first, measure patterns in code (never by eye), list competing hypotheses with evidence for/against each, fix the defect, and add a structural guard.
  - **5 Whys:** Asking "Why did the process allow this?" until you reach an automated check you can add—helpful for quick reflection, though STPA/CAST is stronger when 3 separate factors combined to cause a stall.
- **Negative Feedback Control Loop, Set Point, Gain ($K$), Dampener & Leaky Integrator (`KV-07`):**
  - **Set-point loop:** Like cruise control or a home thermostat—compare actual state (e.g., open `high` findings) against target (`0`), and apply corrective work scaled by gain $K$. If loop gain is too aggressive ($gK \ge 2$), fixes create more churn than they close and the repo oscillates out of control.
  - **Dampener:** Guard that rejects a patch if it increases total critical defects.
  - **Leaky Integrator (`leak_decay`, `cooldown_s`):** Imagine a rain gauge with a slow pinhole drain at the bottom. An occasional `low` finding drips out over time (`leak_decay = 0.5`), so minor nits from last Tuesday don't add up forever; *however*, a sudden downpour of `low` findings in the same package fills the gauge past `thresholds.cruise`, firing a cross-family review and resetting to `0` with a brief `cooldown_s` quiet window so it doesn't double-fire.
- **SPC (Statistical Process Control), Control Charts (`p/u-chart`, `I-MR`) & Deming's Funnel Tampering:**
  - **SPC:** Drawing statistically calculated noise limits around process metrics (`p-chart` / `u-chart` for stall counts; `I-MR` chart for per-stimulus lead times) to separate normal random wobble from a real regression.
  - **Tampering (Deming's Funnel Experiment):** Adjusting routing weights or rules after *every single run* based on random noise. W. Edwards Deming proved mathematically that reacting to random noise within normal bounds **doubles output variance**—making the system less stable than leaving it alone!
- **Holdout Acceptance (`holdout_dir`, `KV-18`) & Goodhart's Law:**
  - **Goodhart's Law:** *"When a measure becomes a target, it ceases to be a good measure."* If an implementing agent can read every test file in the repo, it can tune its code specifically to satisfy visible test quirks while missing the real requirement.
  - **Holdout suite & OS Sandbox / UID Isolation:** Verifier-only acceptance tests kept *outside* the repository (`holdout_dir`) so the implementing family doesn't read them ("teaching to the test"). Path separation stops well-behaved agents; hard **OS UID / container sandboxing** runs the builder under a restricted operating-system user or container so the kernel itself returns `Permission denied` if a shell command tries to peek at `holdout_dir`.
- **Lean / Toyota Production System (TPS) Vocabulary (`docs/VOCABULARY.md` Section L):**
  - **Jidoka (Autonomation):** Stop the line automatically on a failed gate; never integrate broken work "with a note to fix later" (`KV-19`).
  - **Andon Cord:** The stop-the-line cord *any* worker on the floor can pull on spotting danger—encoded as universal `halt` authority (`KV-08`).
  - **Poka-Yoke (Mistake-Proofing & 4-Rung Ladder):** Preventing errors structurally rather than asking agents to "be careful." Ranked best-to-worst: **(1) Control** (impossible by schema/type/lock) $\to$ **(2) Warning** (blocks/alerts immediately) $\to$ **(3) Detection** (caught in downstream review) $\to$ **(0) Rung Zero** (a prose reminder in a markdown file).
  - **Kanban:** Pull-based dispatch under strict WIP caps (`KV-12`).
  - **SMED (Single-Minute Exchange of Die):** Minimizing setup/changeover time (`setup_ms`) so small slices become economical.
  - **Theory of Constraints (TOC) & Drum-Buffer-Rope:** Overall throughput is 100% dictated by the single narrowest **bottleneck** (often final integration or human escalation review). Piling more parallel builders upstream of a busy bottleneck adds zero finished output—pace new work (*rope*) to the bottleneck's speed (*drum*).
  - **Muda (Seven Wastes):** Seven measurable pipeline leaks in `events.jsonl`—unmerged slices (*overproduction*), idle claims waiting for expiry (*waiting*), re-reading huge context (*transport*), extra rounds on trivial nits (*overprocessing*), stale worktrees (*inventory*), agents hunting for files (*motion*), and escaped bugs (*defects*).
  - **Kitting:** Packing a `delegate` handoff with exact file paths, spec IDs, and test commands up front so the worker starts coding immediately instead of burning tokens searching the repo.
  - **Genchi Genbutsu ("Go and See"):** Verify directly against real execution (`reproduced` / `live`) and raw git diffs rather than trusting an agent's confident prose summary.
  - **Heijunka (Load/Mix Leveling):** Preventing huge refactors from starving small urgent fixes (handled via WSJF + slice limits).
  - **Kaizen & PDCA (Plan–Do–Check–Act):** Treating every process tweak as a measurable experiment kept only if `events.jsonl` confirms improvement.
  - **Lights-Out ("Dark") Factory:** Framing for full end-to-end autonomy—earned stage-by-stage only once holdout suites (`KV-18`) and first-pass yield (`first_pass`) prove reliable.

---

## 6. Adaptive Routing, Statistics & Early Bio Nicknames (Wave C & History)

- **Explore vs. Exploit, Multi-Armed Bandit, Beta Distribution ($\operatorname{Beta}(\alpha, \beta)$) & Thompson Sampling *(Wave C — deferred from v0.1)*:**
  - **The problem:** If Claude succeeds on the first 2 slices of a tag, purely greedy routing picks Claude forever (*exploit*) and never learns that Gemini or Codex might be faster or sharper on that tag (*explore*).
  - **Beta prior & Thompson sampling:** Each `(family, capability)` pair keeps a probabilistic batting record `Beta(wins α, losses β)` seeded from your `kvasir.toml` rank list. To route a task, you draw one random sample from each candidate's curve and pick the highest draw—naturally favoring proven winners while still giving uncertain contenders occasional trials.
- **Delta Rule / Rescorla–Wagner / Prediction Error *(Wave C)*:** Updating a family's skill weight nudged by `learning_rate × (actual_result - predicted_score)`—big surprises move weights; expected outcomes barely change them.
- **Correlated Misses ($\rho_{ij}$), Degeneracy, Sycophantic Convergence & Telephone Game:**
  - **Correlated misses ($\rho_{ij}$) & Degeneracy:** Two reviewers from the *same* model family share training blind spots (high miss correlation $\rho$); pairing genuinely different model architectures (*degeneracy* / N-version diversity) slashes the odds that *both* miss the same security bug.
  - **Sycophantic convergence:** When AI reviewers politely agree with a plausible-looking wrong patch instead of challenging it—why one `reproduced` failing test overrides any number of `read`-only approvals (`KV-18`).
  - **Telephone game:** Signal loss when a supervisor agent paraphrases a worker's findings instead of passing exact commit SHAs, file diffs, and test logs.
- **Legacy v1 Biology / Neuroscience Nicknames (`docs/VOCABULARY.md` $\to$ Plain v2 Terms):**
  *(Kept only in `docs/VOCABULARY.md` as design provenance; translated to plain systems English everywhere in `spec/` and the Go CLI.)*

| Older bio term | Plain v2 Kvasir Meaning |
|---|---|
| **Lobe** / **Corpus callosum** | **Model Family** (`claude`, `gemini`, `codex`) / the `.kvasir/` shared bus |
| **Synapse** / **Stigmergy** | Shared `.kvasir/` state directory & blackboard coordination |
| **Impulse** | **Handoff** record (`handoffs/<id>.json`) |
| **Homeostasis** | **Quiescence** (at rest) or a **set-point feedback loop** (active bug control) |
| **Nociception** | **`risk_paths` trigger** (`KV-07`, `KV-18` mandatory cross-family review) |
| **Inhibitory damping** | **`max_rounds` cap** + owner `escalate` (`KV-11`, `KV-19`) |
| **Action-potential / Summation** | **Leaky escalation gate** (`gate.thresholds` + `leak_decay` in `KV-07`) |
| **Refractory period** | **Gate `cooldown_s`** & re-offer **exponential backoff** (`KV-07`, `KV-15`) |
| **Metabolic fuse** / **Interoception** | Per-family **`token_budget` / `wall_timeout_s`** & resource counters in `events.jsonl` |
| **Efference copy** | **Declared `write_scope` / `read_scope`** vs. actual **`touched_write` / `touched_read`** |
| **Neuromodulation** / **Allostasis** | Global **Operating Modes** (`cruise` / `strict` / `incident`) & risk-scaled budgets |
| **Habituation** / **Sensitization** | Suppressing repeated benign `low` findings / temporarily tightening review after an incident |
| **Muscle memory** / **Hibernation** | **Graduated executable checks** (tests/linters) & distilled playbooks |
| **Reconsolidation** / **Sleep replay** | **Evidence decay on file edit** (`KV-09`) / offline `events.jsonl` retrospective |

---

<a id="7-extra-frameworks--acronyms-spotted-in-notesuseful-skillsmd"></a>

## 7. Extra Frameworks & Acronyms from Design Research

- **SDD (Spec-Driven Development), ADR / MADR & NLSpec:**
  - **SDD:** Writing and agreeing on the authoritative spec (`spec/PROTOCOL-V2.md`) *before* any agent writes daemon code.
  - **ADR / MADR (Markdown Architecture Decision Record):** Short, versioned records of hard-to-reverse design choices, options weighed, and verification criteria.
  - **NLSpec (Natural Language Specification):** Structured plain-English specification precise enough for independent agents to implement and test directly.
- **VSM (Viable System Model) & Algedonic Channel:** Stafford Beer's cybernetic org-chart model (`S1` builders, `S2` bus anti-oscillation/locking, `S3*` independent audit, `S5` human owner policy). Its **algedonic channel** is a fast emergency "pain wire" letting any worker alert the top directly—matching `KV-08` (`halt`).
- **Active Inference, Free Energy Principle & Markov Blanket:** Cognitive-science math modeling agents that constantly minimize **surprise** (gap between predicted and actual results) while interacting with the outside world strictly across a well-defined boundary (**Markov blanket**—matching `KV-02` vendor isolation).
- **Cynefin Framework:** Categorizing tasks into *Clear*, *Complicated*, *Complex*, or *Chaotic* so simple tasks don't get over-planned and chaotic incidents halt immediately.
- **FRAM & AcciMap:** Safety-engineering siblings of STPA that map how normal day-to-day timing variations across multiple teams combine to cause an incident.
- **Discrete-Event Simulation (`SimPy`):** Simulating thousands of virtual hours of queues, timeouts, and failovers in Python in a few seconds before building or tuning real daemons.
- **Prior vs. Posterior & Predictive Checks (Bayesian Workflow):** **Prior** = your starting belief before seeing data (`kvasir.toml` rank list); **Posterior** = updated belief after observing real `events.jsonl` outcomes; **Predictive check** = testing whether your statistical model generates realistic data before trusting its routing advice.
- **Six Sigma, `Cp/Cpk` & Western Electric Rules:** Factory quality tools: **Western Electric rules** detect subtle non-random trends on SPC control charts; **`Cp/Cpk`** measures how comfortably a process stays inside tolerance limits; **Six Sigma** focuses on eliminating output variation (useful for bus reliability metrics, *not* for creative software design).
- **Petri Nets / Workflow Nets:** Directed-graph math models with "places" and "tokens" for analyzing concurrent pipelines and deadlocks (TLA+ plays this role for Kvasir).
- **Universal Scalability Law (USL):** Formula showing why adding more parallel workers eventually plateaus (contention on shared locks like `bus.lock`) and can even go *backward* (coherency/coordination overhead across agents).
