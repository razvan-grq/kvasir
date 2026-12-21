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

**CLOSED · LF-004 passed on 2026-12-20.** GR-58 is closed for the tested macOS configuration. See [verification §4](docs/STEP-3.5-VERIFICATION.md) and local `notes/STEP-4-TRIALS.md`. The first three items below retain partial coverage. Their unchecked cases remain parked under Section G.

- [ ] Use deterministic fake adapters to test slow, hung and failed commands, duplicate wakes, busy sessions, restart, lost sessions and changed worktrees. Assert sweeps continue, hangs receive no automatic renewal, pending work recovers and stale epochs cannot deliver after reassignment. *(Unit/fake coverage + real Unix `ExecNotifier` timeout test + real CLI worktree/renew check; dedicated hang `Renew==0` test and live-subprocess exit-code matrix noted in `docs/STEP-3.5-VERIFICATION.md` §4.)*
- [ ] Test a wake for A that claims B, one family switching roles, and a fresh review after rework. Verify context paths from worktrees, missing briefs, interrupted publication, stale reports and retention through `doctor` and `prune`. *(Parallel publication, swapped briefs, report immutability, live-bus `match-report`, and `doctor`/`prune` covered; archive-to-current crash injection and live `IsSessionLost` strings still untested — see `docs/STEP-3.5-VERIFICATION.md` §4.)*
- [ ] Crash the owner after a red `settle` and before `rework`. Recover the outstanding decision with and without a watcher restart. Cover the corresponding failed `land` path and verify no duplicate merge or endless wake loop. *(Watcher-level `failed_settle`/`failed_land` head-comparison recovery tested in `internal/watch/regressions_test.go`; multi-process live-repo owner crash test still open — see §4.)*
- [x] Run repository checks per AGENTS.md and the disposable Git fixture with all three real CLIs and a worker without ticket access. LF-004 on `4b6783a` completed rejection with a reproducer, rework, fresh verification, settlement, local landing, clean landed tests and `doctor` in a run with no reported manual relay or rescue. Delegation to landing took 11m 51s.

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

### F. Round 2 — Independent reverification of S4-001

**Reconciled 2026-12-20** — Both reviews used the `-v2` worktrees at `4bdda69`. See local `notes/GO-REVIEW.md` §13 for the next fixes. The live gate remains open.

This continues the manual review in E. Both reviewers may read the same Round 1 evidence and Gemini’s response. Keep their Round 2 work separate until both reports are in.

- [x] **Gemini** — After committing the fixes, append a response for GR-45 through GR-63 to the primary checkout’s `notes/GO-REVIEW.md`. Include each disposition, supporting evidence, fix SHA if applicable and tests. Freeze one revised commit containing the fixes and regression tests. Verify the diff from Round 1 covers the intended changes.
- [x] **Gemini** — From the primary checkout, set `revised` to the full revised SHA. Preserve both Round 1 worktrees and all reviewer artifacts. Use unused sibling paths if the defaults below are occupied.

  ```sh
  original=9589e30291e61ed3c467ed5926aba02d7d32becf
  git diff --stat "$original..$revised"
  git worktree add --detach ../kvasir-review-codex-r2 "$revised"
  git worktree add --detach ../kvasir-review-claude-r2 "$revised"
  ```

- [ ] **Gemini** — In each new worktree verify `git rev-parse HEAD` equals the revised SHA and `git status --porcelain` is empty. Return **one neutral, copy-ready statement** to the owner. Fill in both full SHAs, each reviewer’s absolute worktree path, read-only paths to §9 and Gemini’s reply in the primary ledger, reproduction artifacts, exact setup and verification commands, checks run or skipped, environment limits and live-gate status. Include the instructions below. Leave dispatch to the owner.

  > S4-001 Round 2. Work only in your assigned Round 2 worktree. Verify HEAD and review the original-to-revised diff against Step 3.5 A–C, AGENTS.md and frozen protocol 0.1.2. Read the Round 1 reconciliation and Gemini’s response. Independently assess all 19 IDs, including the other reviewer’s findings and disputed or deferred items. For each, report original validity, revised behavior and evidence separately. Run independent checks, add local reproducers as needed and flag new regressions separately with severity and file/line. Return your own report to the owner with checks, gaps and verdict. Leave production fixes to Gemini. Do not read the other Round 2 report or any interim adjudication before submitting.

- [ ] **Owner** — Send the identical statement to the separate Codex and Claude review sessions from Round 1 where available. Confirm each session uses its new worktree. If a fresh session is needed, record that in the journal.
- [x] **After both reports** — Reconcile against evidence, append the outcome to the ledger and update the Round 2 table in `notes/STEP-4-TRIALS.md`. Keep unresolved blockers and the live three-provider gate visible. Count this as a follow-up to S4-001.

### G. Round 3 — Final scoped review of S4-001

**Decision** — Can this candidate safely run the disposable macOS three-provider fixture? This scope supersedes the broader §13 fix list for this pass. Keep the v2 baseline at `4bdda6901d9429fe8e0c3234da7a88cb1ce43a6f`. See local `notes/GO-REVIEW.md` §§11–13 for evidence.

- [ ] **Gemini** — Fix the five blockers and the reproduced Darwin first-use failure below. Add permanent regression tests. Preserve the frozen protocol, bus semantics and prior review artifacts. Record commands, results, skips and fix SHAs in a new ledger section.

| ID | Required evidence on v3 |
|---|---|
| GR-64 | After three missing-brief refusals, publishing the brief wakes the pending task without restart or premature claim. Keep retries bounded in frequency. |
| GR-65 | On Darwin, repeat the §12 concurrent first-use registry probe across 100 fresh repositories with 16 callers each. Require zero lock-open failures and propagate unrelated errors. |
| GR-66 | Incidental session-loss text in provider output preserves the ID and never replays work. Explicit provider loss can rebuild once while still authorized. |
| GR-69 | A stale owner hint or a decision resolved between resume and rebuild causes no obsolete action. A still-valid decision recovers. |
| GR-70 | Two simultaneous invocations through real and symlink paths to one repository launch only one owner. Separate forks remain independent. |
| GR-71 | At capacity one, a surviving provider keeps its slot after wrapper death. Another task waits until child exit, then proceeds without manual registry edits. |

- [x] Freeze one revised SHA. Follow E’s worktree and statement procedure using unused `-v3` sibling paths. Give the owner one message for both reviewers with the v2→v3 diff, this scope, evidence paths and exact commands. Run the repository checks in §11.3 and the six targeted cases. Record unavailable checks explicitly.
- [x] **Codex and Claude** — Independently verify the same six cases and inspect the fix diff for consequential regressions only. Return one report each with pass, fail or unverified per case and supporting evidence. Do not reopen the full GR-45–63 list. Reconcile once in the ledger and local trial journal.

**Reconciled on `cd69f49` — HOLD.** Four of six mandatory checks passed. GR-66 and GR-71 failed under additional inputs. Claude’s strict-mode owner stall is GR-74, a separate regression. See local `notes/GO-REVIEW.md` §15 for reproduction and acceptance checks.

- [ ] **Gemini** — One final focused repair for GR-66, GR-71 and GR-74 only. Preserve GR-69’s stale-decision guards. Return one fixed SHA and one clean detached retest worktree.
- [ ] **One reviewer** — Rerun the three affected cases, GR-69 controls and required repository suite. Record the decision separately in S4-001 and apply stop rules 2–4.

**A new finding blocks only if** a reproducer or concrete code path shows that the fixes can lose or duplicate work, violate ownership or isolation, corrupt state or evidence, stall an otherwise viable run, or break a required build or test. Record the impact and compare against v2. Park speculative risks and unrelated failures.

**Parked** — GR-67/68 wake churn, GR-72 retry timing, GR-73/57 diagnostics, GR-61 operator guidance, GR-56 Windows support, extra GR-63 coverage and Section D. Revisit after the fixture, or earlier only with evidence meeting the blocker rule. GR-58 live permissions belong to the fixture. The combined Round 2 overlay includes parked probes. Report their results separately.

**Stop rule**
1. **Pass** when all six checks and required repository checks pass on the same SHA, both reports are reconciled and no consequential regression remains. End code review and run the disposable fixture. Deferred items do not require a clean sweep.
2. **Targeted retest only** if a required check fails or lacks evidence. Allow one focused repair pass, then one reviewer reruns the affected checks and repository suite on the new SHA. Resolve disagreements by reproduction. No automatic full Round 4.
3. **Hold for owner decision** if a blocker, disputed outcome or missing required evidence remains after that retest. Record the exact obstacle and stop. A hold cannot silently become a pass.
4. **Advance to Step 4A only after** the live Section C fixture demonstrates rejection, rework, fresh verification, local landing and a clean `doctor` without manual message relay. Log provider or environment blockers separately.

## Step 4 — Real-World Multi-Family Trial *(Go / No-Go Gate)*

### A. Prove the workflow

- [x] Resolve GR-81 and GR-81.1. Real Git tests passed on `abb100a` for primary and linked checkouts, refusal, retry and recovery. See local `notes/GO-REVIEW.md` §29.
- [x] **Step 3.5 integration gate closed (2026-12-20).** Verified `e7f92ff` + `abb100a` at `1b97f2ceffc76f2191e4daf0196549e9a186677f`. Local main advanced to that exact SHA. See local `notes/GO-REVIEW.md` §31. S4-002 is ready for one fork-only attempt per `notes/SDK-776-HANDOFF.md`.
- [x] Run `kvasir init` on the owner’s openEHR SDK fork, the second unrelated brownfield repository. A01 reached healthy `doctor` and a listening watcher in about 28 seconds (target under two minutes). Prerequisite setup is timed separately.
- [ ] Finish [openEHR SDK #776](https://github.com/ehrbase/openEHR_SDK/issues/776) on the owner's fork. A01 stopped and R2 landed with assistance. Close the independent SDK re-reviews on one recorded product SHA after the ordinal, proportion, multimedia, FLAT and invalid-input checks pass. Preserve the original autonomy result.

#### S4-002-SV1 · Final EHRbase verification for #776

- [ ] **Wait for SDK acceptance and owner dispatch.** Use a fresh Kvasir stimulus and sessions in an isolated local copy of the owner's confirmed EHRbase fork. Rotate from Gemini / Codex / Claude to **Claude owning, Codex implementing the verification harness and Gemini independently reviewing**. Keep SDK and server production code frozen.
- [ ] **Compare the same server revision with two SDK builds.** Prove the loaded SDK identities at runtime. Submit the three unchanged generated STRUCTURED examples using synthetic data, check persisted values and repeated events, and retain the ordinal FLAT control. Record the reported version pair separately when it differs. A baseline pass cannot count as a fix.
- [ ] **Measure the workflow.** Capture setup, bootstrap, handoff and review timings, stalls, wake failures, intervention counts and minutes by actor, observed usage, independent verdict, local target and cleanup. Keep server reproduction, patched behavior and autonomy separate in the trial journal. This is an uncontrolled pilot outside 4B/C.
- [ ] **Stop after 90 minutes from setup or one implementation plus at most one focused harness correction and fresh retest, whichever comes first.** Stop early on verified completion or a decisive blocker. Record unrelated defects and missing evidence, then close this investigation without automatic reruns, production fixes or a wider review.
- [ ] **Decide the 4A workflow gate once.** Require evidence of a real locally landed fix passing the agreed checks without human message relay. Record any unmet condition for an explicit owner decision before [4A.5](#step-4a-5). An HTTP pass or a test-only landing alone cannot establish that gate. Carry the observed friction into the CLI and documentation work.

<a id="step-4a-5"></a>

### Step 4A.5 — Use Kvasir to improve its own CLI

Start after [4A](#a-prove-the-workflow) passes and the #776 result is recorded. Use the pilot's setup steps, stalls and manual interventions to choose examples. **Stop after five working days from the first implementation change or one acceptance pass and one focused fix/retest, whichever comes first.** Record the deadline up front. Freeze scope at kickoff.

#### S4-003 · Self-hosted pilot

Can the operator hand over a brief and come back to an independently reviewed, tested, locally landed change? Measure this once per task below. Keep the existing exit checks and deadline regardless of how much help the pilot needs.

- [ ] **Freeze the runner.** Pin one verified post-#776 Kvasir binary outside the working trees. Record source SHA, absolute path and SHA-256 locally. Use it for every watcher, launcher and bus command across all attempts. Verify the digest before and after each run and before restarts. Build candidates to a separate path and exercise them against disposable state. Stop on a mismatch and record the interruption. Never upgrade the runner mid-pilot.
- [ ] **Delegate one task per item** through Kvasir with a brief, acceptance checks and budget. Claude owns planning and delegation, Gemini implements and Codex independently reviews each delivery. Land locally on `feature/cli-pilot`. Record deviations. Skip the optional cleanup if unjustified. Keep rework and retries under the original task.
- [ ] **Measure operator effort.** Record counts and hands-on minutes for planned setup and acceptance, passive checks, clarifications, relays, manual wakes, permissions, recovery and technical decisions. Separate human, external supervisor and in-band agent actions. Report first-attempt landings without outside help over all attempted tasks, including failures, and how many needed no monitoring.
- [ ] **Keep S4-003 separate.** Follow the local trial journal and [trial schema](spec/measurements/README.md) with `study = pilot` and `controlled = false`. Exclude the entire pilot, including retries and rehearsals, from 4B project and task counts, checkpoints and the 25 comparisons.

#### Work in priority order

- [ ] **Explain progress and stalls.** Extend `kvasir status` and relevant help/errors. Show the last confirmed action, next family and role, handoff, round/epoch, worktree and how to inspect changes, review verdict and landing branch/commit when available. Distinguish running, waiting, blocked and unknown from evidence. Give one safe next action for a failed launch or an incomplete owner decision. Never retry work just to inspect it.
- [ ] **Check setup before spending tokens** (part of [CS-14](docs/COLD-BACKLOG.md#cs-14)). Reuse `init` and `doctor` where practical. Check configuration, executable paths, worktree access and whether the target branch is free. Name the failing check and remedy. Mark provider permissions and quota unknown when untested. No live calls or automatic grants.
- [ ] **Run an offline demo** (CS-20). With Git and Kvasir installed, `kvasir demo` runs without prompts, credentials or provider CLIs in a disposable repository. Label simulated providers and exercise the real watcher, claims, worktrees, review and landing. Show the patch, failing review test, rejection, rework, fresh approval, local diff, tests, `doctor` result and trace location. Document cleanup. Start from the [CLI lifecycle test](cmd/kvasir/cli_test.go) and [fixture](docs/STEP-3.5-VERIFICATION.md).
- [ ] **Publish two short README paths** (CS-21 and part of [CS-22](docs/COLD-BACKLOG.md#cs-22)). Cover clean clone to demo and disposable repo to first live claim with example `kvasir.toml`, brief and [playbook](docs/WORKER-PLAYBOOK.md). Explain prerequisites, costs, scoped permissions, branch setup, finding changes, stopping safely and cleanup. Use public files and portable paths throughout.
- [ ] **Limit code cleanup to two small changes at most.** Pick duplication or confusing error handling exposed by these paths in the CLI, watcher or session adapters. Cover each with a regression test. Skip cleanup without a concrete example. Leave Step 3.5 D, wider refactors, dashboards and routing for separate decisions.

#### Exit checks and stop rule

| Check | Evidence for a pass |
|---|---|
| First use | From a clean clone with documented prerequisites, reach the demo result in ≤5 minutes using only public instructions. Record commands, manual config edits, help requests and elapsed time. Label a maintainer rehearsal if no new user is available. |
| Repeatability | Two offline runs on the recorded host each take under two minutes and reach the same decisions. Confirm success, failure and cancellation leave the caller's repository untouched. |
| Setup | Follow the public example through the last offline check. Detect a missing executable and a checked-out target, then clear both checks after correcting the setup. Record setup time and manual edits separately from the demo. |
| Diagnosis | With a missing launcher and an incomplete owner decision simulated separately, identify the blocker, responsible actor and safe next step within 60 seconds each using CLI output alone. On the successful path locate the worker diff and landed commit. |
| Compatibility | Run the standard Go checks and CLI regression tests. Preserve commands, flags, exit codes, parseable `--json` stdout and separate stderr diagnostics. Keep protocol 0.1.2 and the event schema frozen. |

- [ ] Record pass, miss or unverified per check, the tested candidate SHA and operator time in the trial journal. Time S4-003 setup through first claim separately from the first 4B project.
- [ ] **Close early on all passes. At the limit, park every remaining usability or cleanup miss in the [cold backlog](docs/COLD-BACKLOG.md) and start 4B on a verified SHA.** Use the last safe, passing baseline if the candidate is unsafe or required checks fail or remain unverified. Only a reproduced safety failure or inability to run or measure a real task on that baseline can hold 4B. Escalate that specific blocker to the owner without restarting the polish cycle.

### B. Measure repeated runs across projects

- [x] Record S4-001 in the local journal `notes/STEP-4-TRIALS.md` as a manually coordinated baseline for the Step 3.5 review. Keep #776 as the first live workflow trial.
- [x] After Gemini replies to GR-45–63, record the response, evidence-based verdict and independent fix verification separately per ID. Preserve original attribution and report confirmed, rejected and unresolved counts by reviewer overlap. Count the coverage gap separately.
- [ ] After [Step 4A.5](#step-4a-5), collect **60 distinct tasks across 6 projects**, including the SDK. Select **25 of the 60 tasks** for the controlled comparisons in C before seeing implementation quality. Spread them across projects and risk groups. Count each task once, including failures. Link retries, revisions and additional reviewers to the original task.
- [ ] Analyze cumulative results after **15, 30 and 45 tasks**, then summarize at **60**. Use the local trial journal to track project mix, completed and incomplete comparisons, quality, cost, operator time and evidence gaps. Treat these as planning targets. Leave unsupported conclusions open.
- [ ] Use the [trial schema and methodology](spec/measurements/README.md) in local `notes/measurements/trials.jsonl` with stable project and task IDs and a unique run ID per attempt. Record language, build system and project-specific skills once per project, updating them when they change. Derive timings and outcomes from traces where possible.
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

### C. Compare review strategies at equal total budget

Run this comparison on selected fixes across projects after the workflow pilot. Use isolated experimental reviews and record results in the trial journal. Preserve [KV-11 and KV-18](spec/PROTOCOL-V2.md). Internal reviews cannot satisfy mandatory cross-family verification.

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

### D. Optional replication on contributors’ personal projects

- [ ] Once the local baseline is useful, pilot an opt-in, versioned summary export. Let contributors inspect a local file before sharing it with an owner-designated private collection. Keep code, prompts, raw traces, repository identifiers and credentials local.
- [ ] Record OS/architecture, Kvasir and CLI versions, project characteristics, available providers and actual model assignments. Accept partial comparisons and mark unavailable arms explicitly. Report external results separately before comparing matched environments and strategies.

## Phase 2 — Remote Release, Identity & Adaptive Math *(only after Step 4 succeeds)*
- [ ] Push repository to GitHub, wire single-runner 5-target Go release workflow + provenance
- [ ] Finalize the `kvasir` woodcut/alchemical logo from local `notes/assets/` (borderless light/dark PNGs)
- [ ] Layer in Wave C empirical math once `events.jsonl` has real data: Thompson sampling routing (`§4.6`), correlated-miss diversity (`§4.8`), `kvasir dream` fixed-point compaction (`§3.3`), and `nociception` path hooks (`B-02`)
