---
name: audit-state-machine
description: >-
  Audit protocol and daemon state machines (such as Kvasir Stimulus and Handoff
  lifecycles) by building the full (State x Verb) transition matrix and attacking
  it for illegal transitions, lost wakeups, double holders, ABA / stale-epoch
  writes, stranded non-terminals, lock-order inversions, and failing-mutation
  controls.
license: Apache-2.0
metadata:
  inspired_by:
    - https://github.com/ben-manes/caffeine/blob/master/.claude/skills/audit-state-machine/SKILL.md (Apache-2.0)
    - https://github.com/BuilderIO/agent-native/blob/main/.agents/skills/verify-execution-lease/SKILL.md (MIT)
---

# Audit State Machine

Methodology adapted for Kvasir from `ben-manes/caffeine` (`audit-state-machine`, Apache-2.0) and `BuilderIO/agent-native` (`verify-execution-lease`, MIT).

Point-by-point code or prose reviews check one rule at a time and miss multi-step interleavings. This skill constructs the **complete `(State × Verb)` transition table** for every coupled state machine on the bus and attacks every cell—both allowed transitions and rejected cells.

## Target Machines in Kvasir

1. **Machine 1 — Handoff Lifecycle (`handoffs/<id>.json` / `dlq/<id>.json`):**
   - States: `ready`, `claimed`, `delivered` (`implement` only), and absorbing terminals `settled`, `escalated`, `dlq`.
   - Kinds: `implement`, `verify`, `tiebreak`.
2. **Machine 2 — Stimulus Lifecycle (`stimuli/<stm>.json`):**
   - States: `active`, and absorbing terminals `settled`, `escalated`.
   - Coupled branch state: `kvasir/<stm>/integration`, `tested_commit`, `failed_land_commit`, `slice_count`.
3. **Machine 3 — Bus Mode & Drain Envelope (`bus.json`):**
   - Modes: `cruise`, `strict`, `incident` (`halt` / `resume`), orthogonal `drain_until_ns` (`reset` / auto-drain), `seq`, `last_now_ns`, per-capability `gates`.

## Step-by-Step Audit Procedure

### 1. Build the Complete `(State × Verb)` Matrix
List every verb (`delegate`, `claim`, `renew`, `deliver`, `release`, `fail`, `expire`, `settle`, `rework`, `land`, `escalate`, `halt`, `resume`, `reset`) against every `(bus.mode, stm.status, h.kind, h.status)` combination:
- What guards must hold?
- Which lock(s) protect the step, and if a subprocess runs outside `bus.lock` (under `merge.lock`), **which guards are re-verified** when `bus.lock` is re-acquired to commit?
- In rejected cells, verify **zero partial mutation** (neither JSON files, git refs, `gates`, nor `seq` advance on a rejected call, unless an explicit failure transition is specified).

### 2. Run the Six Structural Attacks

1. **Lost Wakeup / Stranded Ready (`L1`):**
   - Can a `ready` handoff sit uncollected forever while an eligible family is healthy?
   - Check rank-0 offline/excluded failover (`wake_grace_s` indexing over eligible under-WIP `E \ tried_families`), `drain_until_ns` expiry, `incident -> resume` wake timer rebasing (`resumed_at_ns`), and `tried_families` wrap-around when `|E| == 1` (e.g., 2-family `verify`).
2. **Double Holder / Split-Brain Commit (`KV-21`, `KV-22`):**
   - Can two families hold `claimed` simultaneously, or can a deposed `claim_epoch` mutate `h`, `kvasir/<stm>/integration`, or `target_branch` after an `expire -> claim` takeover?
   - Trace a slow subprocess (`integration_cmd` under `merge.lock`) racing against `halt` or `escalate` (under `bus.lock`).
3. **ABA Across Rework & Re-Offer (`KV-13`):**
   - When `h` cycles `claimed -> ready -> claimed` (re-offer) or `delivered -> ready -> claimed` (`rework`), verify `claim_epoch` **never resets** and stale tokens from earlier rounds/attempts always fail fencing.
4. **Absorbing Terminal & Resurrected Node (`KV-22`):**
   - Can any path mutate a record once it enters `{settled, escalated, dlq}` (including side-effect mutations like decrementing `child_budget` on an already-`settled` child)? Keep terminal records strictly immutable.
5. **Coupled-Machine Deadlock or Livelock (`KV-23`, `L2`):**
   - Can `Stimulus` close prematurely between waves, or stay `active` forever because a child handoff is stranded, `dlq` fails to propagate, or `land` loops on an unfixed merge commit?
   - Verify **every** non-root step strictly decreases the Dershowitz–Manna active multiset potential `Ψ` (check spawned children *after* an earlier sibling already left `Ψ`!).
6. **Lock-Order & Crash Atomicity (`KV-03`):**
   - Verify total lock ordering (`merge.lock` → `bus.lock`, never reverse) and confirm crash/kill at any point leaves valid JSON (`temp -> fsync -> rename`) and OS-released locks.

### 3. Mandatory Failing-Mutation Controls (TLC / Model Tests)
When paired with a TLA+ spec (`spec/tla/`) or Go model test, run the **controls before trusting a pass**. Every control restores one bug by toggling a constant and **must fail**:
- `MutDropDeliverEpochCheck`: deposed worker overwrites newer state (`KV-22` must fail).
- `MutDropClaimEpochIncrement`: ABA collision across re-claims (`KV-21`/`KV-22` must fail).
- `MutDisableExpire`: wedged holder blocks completion (`L1`/`L2` liveness must fail).
- `MutUnboundedRenew`: renewing past `L_max` / `max_renewals` stalls forever (`L2` must fail).
- *(Plus any newly discovered bug added as a permanent regression control.)*

## Output Format

For each finding, report:
1. **Cell & Interleaving:** numbered step-by-step trace naming exact verbs, actors, epochs, and locks.
2. **Violated Property:** which safety (`KV-21`..`KV-23`) or liveness (`KV-24` `L1`/`L2`) guarantee breaks, and the observable harm.
3. **Structural Fix & Control:** exact guard/transition change + the mutation control or test that locks it shut.
