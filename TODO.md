# Kvasir — Staged Execution Plan

**Stack decision:** **Go (`CGO_ENABLED=0`)** — single static binary across macOS (`arm64`/`amd64`), Linux (`amd64`/`arm64`), and Windows (`amd64`) built in seconds on one runner; native goroutines/`context` for `watch` daemons; build-tagged cross-platform file locks (`Flock` / `LockFileEx`); `go test -race` + native fuzzing (`testing.F`). Minimal deps (stdlib + at most one pure-Go TOML/YAML parser).

---

## Where the Math Fits (3 Waves — Not All at Once)

- **Wave A — Inside the Spec & TLA+ (Step 1–2):** Structural invariants that shape the schema and state machine (`§4.2` Bernstein scopes, `§4.4` `claim_epoch` + `L_max` lease cap + Dershowitz–Manna root rounds + `L1`/`L2`, `§4.5.3` metastable drain/reset, `§4.7` $\Phi \times \Gamma$ evidence lattice, `§4.10` `events.jsonl` fields).
- **Wave B — Pure Go Packages + Fuzz Tests (Step 3):** Deterministic math with simple sensible defaults (`§4.7` lattice meet/join/decay, `§4.3` leaky integrator + cooldown + nociception disjunct, `§4.5.2` backlog backpressure cap $L_{\max}$, `§3.1` greedy conflict-graph wave coloring).
- **Wave C — Post-Data Empirical Calibration (Phase 2+):** Statistical/adaptive formulas *only after* real `events.jsonl` data exists (`§4.6` Beta/Thompson routing + delta-rule weights, `§4.8` correlated-miss diversity $\rho_{ij}$, `§4.5.1` set-point gain $K$, `§4.5.3` synthetic metastable simulations).

---

## Step 1 — 1-Page Protocol Spec (`spec/PROTOCOL-V2.md`)
- [x] Follow `apache/iceberg` `spec-review` discipline: state valid states & invariants (not procedures), say each rule once, use RFC 2119 deliberately
- [x] Freeze the handoff tuple (`id`, `stm`, `parent_id`, `kind`, `capability`, `write_scope`, `read_scope`, `round`, `max_rounds`, `child_budget`, `claim_epoch`, `lease_cap_s`, `status`, `verdict`, `evidence: (fidelity, permanence)`)
- [x] Freeze the state machine (`ready -> claimed -> delivered -> settled | escalated | dlq`, `claimed -> settled` for reviews, `open` / `land` on `kvasir/<stm>/integration`) + explicit metastable `reset/drain` valve
- [x] Freeze the commit & settlement guards (scope containment, fencing epoch match, evidence floor) + serialized `merge.lock` integration & external holdout checks
- [x] Freeze `events.jsonl` schema (logging `FORMAL-MODEL.md §4.10` & `§5.3` fields from Day 1 with `ts_ns` and `seq`)
- [x] Freeze `kvasir.toml` config format (`families`, `roles` & `capabilities` ranked failover, `risk_paths`, integer `gate`, `limits`) + `<UserConfigDir>/kvasir/holdouts.toml`
- [x] Add the $\mu$ math-object column to [docs/VOCABULARY.md](docs/VOCABULARY.md) (`FORMAL-MODEL.md §4.9` & `§5.1`)

## Step 2 — TLA+ Model-Check of the Lease & Epoch Kernel *(before writing daemon code)*
- [x] Write a compact TLA+ spec of `claim`, `renew` (bounded by `L_max`), `expire`/re-offer, `deliver` (epoch-fenced), `settle`, `escalate`, and `reset`
- [x] Verify safety invariants: single holder, monotonic epochs, stale epoch never commits (`C-13`), at most one completion per handoff, waves satisfy Bernstein's conditions
- [x] Verify liveness under weak fairness: `L1` (no stranded ready handoff) and `L2` (every stimulus ends settled or escalated)
- [x] Verify 4 mandatory failing mutations (`BuilderIO/agent-native` pattern): drop epoch check on deliver, drop epoch increment on claim, remove `expire`, allow unbounded `renew` *(expanded to 20 single-guard failing-mutation controls in `spec/tla/mutations/` against `spec/PROTOCOL-V2.md` `0.1.2`; see `docs/TLA-REPORT.md`)*

## Step 3 — Thin Go CLI (`kvasir`) + `-race` / Fuzz / Lint Suite
- [x] Local `git init` + `sh scripts/install-hooks.sh`: check in Commit #1 preserving the `.gitignore`-filtered baseline (`spec/`, `docs/`, `scripts/`, `.agents/skills/`, `AGENTS.md`, `README.md`, `TODO.md`, and `.gitignore`, keeping `/notes/` and `/CLAUDE.md` local-only); enforce **Conventional Commits 1.0.0** on every subsequent commit
- [x] Initialize Go `1.27+` module (`CGO_ENABLED=0`) with clean DDD/hexagonal splits & Go tooling (`tools/go.mod` + `.golangci.yml` v2 enforcing `gocyclo <= 10`, `nolintlint`, `formatters: [gofumpt]`, `perfsprint`, `prealloc`, `govulncheck`): zero-IO `internal/model` (handoff, $\Phi \times \Gamma$ evidence lattice, leaky gate, `KV-10` scopes), `internal/bus` (consumer ports, `*os.Root` atomic writes, cross-platform locks, fencing, `dlq/`, `events.jsonl`), `internal/worktree` (per-slice git worktrees + scope guard), `internal/watch` (zero-LLM daemon + pluggable family wake hooks)
- [x] Implement core commands (`cmd/kvasir`, dual `--json` agent + human UX) — all 14 `0.1.2` protocol verbs (`open`, `delegate`, `claim`, `renew`, `deliver`, `release`, `fail`, `rework`, `settle`, `land`, `escalate`, `halt`, `resume`, `reset`, with `expire` swept automatically by `claim`/`watch`) plus operational subcommands (`init` for bus dir + `.git/info/exclude` + starter `kvasir.toml`, `watch`, `status`, `doctor`, `prune`)
- [x] Enforce `golangci-lint run` (`gocyclo <= 10`), `go test -race ./...`, `testing/synctest` watcher timer tests, `testing.AllocsPerRun` + `-benchmem` zero-alloc string/path benchmarks, and native Go fuzz/property tests (stdlib `testing.F` + exhaustive lattice checks + seeded `math/rand/v2` DST with built-in ~15-line slice-deletion shrinker; no `rapid`) on the evidence lattice, leaky gate, and fencing transitions *(full multi-family reference oracle `GR-24` parked for post-Step-3 polish)*
- [x] Add trace conformance check (`events.jsonl` validated against the `spec/PROTOCOL-V2.md` `0.1.2` state machine)

## Step 3.5 — Named headless sessions and shared briefs

**Exit criterion** — Give the owner a task once. The implementer, reviewer and owner complete a rejection, rework and successful landing without a human relaying messages or watching terminals.

Keep the frozen `0.1.2` protocol intact. Use adapters and local files under `.kvasir/` for this trial. The bus governs claims, epochs, reviews and integration. Binding plan enforcement remains [CS-08](docs/COLD-BACKLOG.md).

**Implementation scope for Gemini** — Implement A–C. Track D separately. Follow [AGENTS.md](AGENTS.md) and [KV-02, KV-11–14, KV-17–19](spec/PROTOCOL-V2.md). Start with [the watcher](internal/watch/watcher.go), [CLI wiring](cmd/kvasir/ops.go), [claim selection](internal/bus/lifecycle.go) and [owner failure guards](internal/bus/integrate.go). Keep provider logic outside the bus. Preserve existing CLI, configuration and event schema compatibility.

**Review handoff for Gemini** — After A–C, prepare the two worktrees and the owner's message in E before Step 4. D is independent of this handoff.

### A. Named sessions and wake adapters

- [x] Change Go dispatch in `internal/watch`. Today synchronous `c.Run()` blocks sweeps, wake errors are ignored and in-memory flags mark wakes sent before success. Bound concurrent execution, apply timeouts and cancellation to wake and alert commands, and keep sweeps and other families responsive. Document shutdown and `watch --once` behavior.
- [x] Keep `KVASIR_FAMILY` and `KVASIR_WAKE_REASON`. Pass separate machine-readable fields for wake type, stimulus and applicable handoff, round and epoch. Treat wakes as hints. Recheck live state before acting and discard obsolete work.
- [x] Reserve free family execution capacity **before** claiming. Only the worker adapter calls `claim` on a ready wake. KV-12 selects by actor across stimuli, so immediately bind the session, brief, worktree and epoch to the **returned assignment**, even if different from the hint. Never queue a claimed task behind a busy session. Release a claim that cannot start when still authorized. Owner wakes resume the owner without claiming.
- [x] Support Codex, Claude and Gemini headless CLIs. Create on demand, scope mappings to the repository instance and resolve logical names to explicit provider IDs via supported interfaces. Never resume “latest” or inspect private provider directories. Use the current worktree on each invocation.

| Role | Example logical name | Reuse boundary |
|---|---|---|
| Owner | `codex-kvasir-sdk-776-owner` | One per stimulus and family |
| Implementer | `gemini-kvasir-sdk-776-implement-h01` | Same family and implementation handoff through rework |
| Verifier | `claude-kvasir-sdk-776-verify-h02` | Fresh for every review handoff |
| Tiebreaker | `codex-kvasir-sdk-776-tiebreak-h04` | Fresh for every tiebreak handoff |

- [x] Enforce one active invocation per session, including restart and manual takeover. A fresh session never changes family eligibility or review exclusions. Rebuild lost sessions from current bus state and shared context.
- [x] The worker explicitly renews its own lease on progress using its actor and current epoch. Never renew from process liveness alone. Respect renewal limits and stop work on loss of ownership. Leave expiry to the existing bus sweeps.
- [x] Retain pending wakes while busy. Reconcile from bus state after exits, timeouts and watcher restarts without a second authoritative queue. Retry transient failures with bounded backoff. Report exhausted retries, missing CLIs, authentication or permission failures and actionable recovery steps.
- [x] Recover owner decisions even when status is unchanged. If an owner exits after a failed `settle` or `land`, inspect `failed_settle_head` or `failed_land_commit` and current guards. Wake for corrective action or escalation without repeatedly retrying the same blocked merge.

### B. Shared intent and two-way communication

- [x] Adapters own `.kvasir/context/<stm>/` under the primary repository. Pass its absolute path as `KVASIR_CONTEXT_DIR` to workers in every worktree. Publish complete files atomically, preserve revisions and retain reports after settlement. Context confers no bus authority. Keep it outside `doctor` validation and `prune` cleanup.
- [x] Before delegation, publish a source snapshot with provenance, owner objective, constraints, acceptance cases, skill references and a handoff brief identifying its objective revision, assignment and deliverables. Treat external text as untrusted evidence. Record decisions explicitly. Surface missing or inconsistent context before work begins.
- [x] Before delivery, publish a report keyed by handoff, round, epoch and commit. Include rationale, tests, results, uncertainties and finding IDs with expected behavior and reproducers. Consume only reports matching accepted bus deliveries. Point rework to the applicable rejection and test.
- [x] Supply one shared worker playbook and example artifacts. Cover setup, permissions, adapter claim versus worker renewal, manual takeover, delivery, review, rework, escalation and exit. Reviewers and tiebreakers assess source and acceptance cases before consulting implementation rationale. Keep rationale out of their initial prompts.

### C. Prove the loop before #776

- [x] Use deterministic fake adapters to test slow, hung and failed commands, duplicate wakes, busy sessions, restart, lost sessions and changed worktrees. Assert sweeps continue, hangs receive no automatic renewal, pending work recovers and stale epochs cannot deliver after reassignment. *(Unit/fake coverage + real Unix `ExecNotifier` timeout test + real CLI worktree/renew check; dedicated hang `Renew==0` test and live-subprocess exit-code matrix noted in `docs/STEP-3.5-VERIFICATION.md` §4.)*
- [x] Test a wake for A that claims B, one family switching roles, and a fresh review after rework. Verify context paths from worktrees, missing briefs, interrupted publication, stale reports and retention through `doctor` and `prune`. *(Parallel publication, swapped briefs, report immutability, live-bus `match-report`, and `doctor`/`prune` covered; archive-to-current crash injection and live `IsSessionLost` strings still untested — see `docs/STEP-3.5-VERIFICATION.md` §4.)*
- [x] Crash the owner after a red `settle` and before `rework`. Recover the outstanding decision with and without a watcher restart. Cover the corresponding failed `land` path and verify no duplicate merge or endless wake loop. *(Watcher-level `failed_settle`/`failed_land` head-comparison recovery tested in `internal/watch/regressions_test.go`; multi-process live-repo owner crash test still open — see §4.)*
- [ ] Run repository checks per AGENTS.md. Run a disposable Git fixture with all three real CLIs and a worker without ticket access. Reject with a reproducer, rework, reverify, settle, land locally and run `doctor`. Record CLI versions, commands, results, manual interventions, wake failures, elapsed time and available usage alongside the trace. Report any untested provider explicitly and leave the live gate open until verified. *(Repo checks green; live 3-CLI fixture run remains OPEN — see `docs/STEP-3.5-VERIFICATION.md` §4.)*

### D. Deferred Go maintenance (separate from the A–C gate)

- [ ] GR-24 — Add a reference oracle for accepted and refused transitions, reviews, tiebreaks, escalation, expiry, multiple stimuli and the termination measure.
- [ ] GR-42 and GR-43 — Propagate directory synchronization errors and validate event mode against replayed mode across transitions.
- [ ] GR-35 and GR-44 — Avoid repeated full-log scans for drain counts, sequence lookup and torn-tail recovery. Test records spanning the read boundary.
- [ ] GR-31 — Split `GitRepo` by consumer on the next relevant interface change.

### E. Independent review of the Step 3.5 candidate

- [ ] **Gemini** — Commit the complete candidate including this checklist, record the full pre-implementation base and candidate SHAs, and verify that the proposed diff covers A–C. Keep the candidate fixed for both reviews.
- [ ] From the primary repository root, set `candidate` to that full commit SHA and run the commands below. Use unused sibling paths if either path is occupied. Preserve existing worktrees and files.

  ```sh
  git worktree add --detach ../kvasir-review-codex "$candidate"
  git worktree add --detach ../kvasir-review-claude "$candidate"
  ```

- [ ] Verify each worktree independently with `git rev-parse HEAD` and `git status --porcelain`. Both must be clean at the same candidate SHA. Record absolute paths. Git-ignored `notes/` stays in the primary checkout. List any necessary shared references by absolute path for read-only access.
- [ ] **Gemini** — Give the owner one neutral, copy-ready statement to send to both reviewers. Include both SHAs, the reviewer-to-worktree mapping, reference paths, setup and verification commands, checks run or skipped and any environment limitations. Omit implementation rationale and suggested findings. Leave dispatch to the owner.
- [ ] **Owner** — Send the same statement to fresh Codex and Claude sessions. Include the following instructions in the statement.

  > Work only in your assigned worktree. Verify HEAD against the candidate SHA and review the base-to-candidate diff against AGENTS.md, Step 3.5 A–C and frozen protocol 0.1.2. Run independent checks and add local regression tests or reproducers as needed. Return a separate report to the owner with severity, file and line, evidence, checks run, gaps and verdict. Leave production fixes to Gemini. Do not consult the other review, shared review ledger or implementation rationale before submitting.

- [ ] **After both reports arrive** — Reconcile findings, append the outcome to the primary checkout's review ledger, have Gemini commit confirmed fixes and reverify the revised SHA. Preserve reviewer artifacts until reconciliation is complete.

## Step 4 — Real-World Multi-Family Trial *(Go / No-Go Gate)*

### A. Prove the workflow

- [ ] Run `kvasir init` on the owner’s openEHR SDK fork. This is the second, unrelated brownfield repository.
- [ ] Start with [openEHR SDK #776](https://github.com/ehrbase/openEHR_SDK/issues/776) on the owner's fork only. Use Codex, Gemini and Claude with the openEHR specification skill. Reproduce the three reported failures and check semantic round trips, FLAT compatibility and invalid-input handling. Record SDK and server-level results separately.
- [ ] Record bootstrap time from starting `init` to a working `doctor` and watcher (target under two minutes). Report prerequisite setup separately. Pass the workflow gate when a real fix lands locally, passes the agreed checks and needs no human message relay. Document any failures and rerun before advancing.

### B. Measure repeated runs across projects

- [x] Record S4-001 in the local journal `notes/STEP-4-TRIALS.md` as a manually coordinated baseline for the Step 3.5 review. Keep #776 as the first live workflow trial.
- [ ] After Gemini replies to GR-45–63, record the response, evidence-based verdict and independent fix verification separately per ID. Preserve original attribution and report confirmed, rejected and unresolved counts by reviewer overlap. Count the coverage gap separately.
- [ ] After #776, collect multiple runs per project across the SDK and at least one unrelated codebase. Include distinct tasks in each project. Label repeat attempts on the same task separately so retries do not inflate the number of independent examples.
- [ ] Use stable project and task IDs plus a unique run ID in each local journal. Record language, build system and project-specific skills once per project, updating them when they change. Derive timings and outcomes from traces where possible.
- [ ] Before assigning each task, record the base commit, task type, expected difficulty, acceptance checks and budget. Compare Kvasir with manually coordinated families and a single family using its native workers. Match comparable tasks and rotate assignments within each task type. For repeat runs use the same starting commit, fresh sessions and no access to prior solutions.
- [ ] Join `events.jsonl` to a local trial journal by run, stimulus, handoff, round and epoch where applicable. Record actual family, role, model/version, reasoning effort, CLI version, skills and observable subagent use. Keep the frozen event schema unchanged. Mark missing data unknown.

| Hypothesis | Measures and comparison |
|---|---|
| Coordination saves operator time | Compare human minutes and intervention counts for relays, recovery and engineering decisions separately. Track failed wakes, time to first claim, elapsed time to land or stop, rework rounds and escalations. |
| Families specialize by task and role | For owner planning, count missed requirements and scope corrections against the original brief. For implementation, compare first-pass acceptance, eventual acceptance, regressions and time by task type. Record planning as owner activity. |
| Reviewer value depends on the implementer | For each ordered implementer → reviewer pair, count reviews, distinct confirmed catches by severity, false alarms, unresolved findings and defects missed but found by holdouts or later checks. Confirm with a reproducer or independent adjudication. Compare reviewers on equivalent candidates before attributing an effect to the pair. |
| Capacity and price affect the best allocation | Record observed quota limits, wait time, failovers, reported tokens and metered spend across all workers, retries and reviews. Separate subscription fees from incremental charges. Compare total spend and human minutes per accepted fix at comparable quality, including failed attempts in totals. |

- [ ] Report distinct tasks, attempts, successes and failures by project and task type, with medians, ranges, missing observations and later defects over a common follow-up window. Compare within projects first, then identify patterns that recur or reverse across projects. Flag comparisons dominated by one repository.
- [ ] State which hypotheses the data support, contradict or leave unresolved. Treat #776 as one pilot. Keep routing manual pending [CS-11 and CS-12](docs/COLD-BACKLOG.md).

## Phase 2 — Remote Release, Identity & Adaptive Math *(only after Step 4 succeeds)*
- [ ] Push repository to GitHub, wire single-runner 5-target Go release workflow + provenance
- [ ] Finalize the `kvasir` woodcut/alchemical logo from local `notes/assets/` (borderless light/dark PNGs)
- [ ] Layer in Wave C empirical math once `events.jsonl` has real data: Thompson sampling routing (`§4.6`), correlated-miss diversity (`§4.8`), `kvasir dream` fixed-point compaction (`§3.3`), and `nociception` path hooks (`B-02`)
