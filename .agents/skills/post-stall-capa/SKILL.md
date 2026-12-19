---
name: post-stall-capa
description: >-
  Investigate multi-family stalls, escalations, DLQ entries, or false halts in
  Kvasir using events.jsonl and git history. Enforces "compute, do not eyeball"
  and "rank, do not conclude", outputting ranked causal hypotheses with
  confirming/killing tests and a graduated Poka-Yoke check per KV-20.
license: Apache-2.0
metadata:
  adapted_from: https://github.com/anthropics/claude-plugins-official/blob/main/plugins/claude-for-manufacturing/skills/root-cause-capa/SKILL.md
  adaptation: Adapted from manufacturing ERP/historian inputs to Kvasir .kvasir/events.jsonl, git worktrees, and KV-20 check graduation.
---

# Post-Stall Root Cause & Check Graduation (CAPA)

Adapted for Kvasir from `anthropics/claude-plugins-official` (`root-cause-capa`, Apache-2.0), paired with `stpa-control-audit` and `poka-yoke`.

Use when closing an `escalated` stimulus (`KV-20`), diagnosing a `dlq` handoff, auditing `halt_confirmed == false` incidents, or running an empirical Step 4+ retrospective on `.kvasir/events.jsonl`.

## Two Governing Rules

1. **Compute, do not eyeball.** Calculate round counts, lease expirations, `claim_rank` inversions, token/latency distributions, and retry clustering with a script over `.kvasir/events.jsonl` and `git log`—never assert "Family X kept timing out" from skimming prose.
2. **Rank, do not conclude.** Output ranked candidate causal chains, each carrying **supporting evidence**, **contradicting evidence**, and **the concrete test or trace query that confirms or kills it**. A confident wrong root cause closes the investigation and ships a useless rule.

## Workflow

### Step 1 — Align Ordering & Verify Trace Integrity
- Use `seq` (`KV-04`) and `claim_epoch` (`KV-13`) as authoritative causal order—never correlate across raw caller wall-clock strings. Check whether `bus.last_now_ns` clamping or sleep gaps occurred in the window.
- Run trace conformance (`KV-25`) on `.kvasir/events.jsonl` first to distinguish a **bus bug** (illegal transition) from a **policy / agent stall** (legal transitions failing to converge).

### Step 2 — Compute Quantitative Signals
Run a quick script over `events.jsonl` + git commits in the stimulus window:
- Rounds spent, `reoffer_count` triggers (`expire` vs `fail` vs `release`), and `family_wip` / `stm_wip` at each failure.
- Scope footprint (`slice_files`, `slice_loc`, `write_scope` vs `touched_write`, `evidence_stale` overlaps).
- Review delta (`findings` severity vs `confirmed`, `holdout_passed`, `integration_passed`).
- Report checks that came back clean separately from checks that **could not run** (`null`).

### Step 3 — Build Ranked Candidate Causal Chains (STPA Lens)
Ask *which control constraint or feedback signal failed* (not "which model was dumb"):
- Rank top 2–3 candidate chains by evidential weight.
- For each chain, list: `Evidence For` (`seq` IDs + commit SHAs), `Evidence Against`, and `Confirm / Kill Test`.

### Step 4 — Graduate a Structural Check (`KV-20` Thymic Selection)
Before closing the `escalated` stimulus:
1. Classify the proposed fix on the `poka-yoke` ladder (**Rung 1 Control** > **Rung 2 Warning** > **Rung 3 Detection** > **Rung 0 Prose**).
2. **Thymic selection (`KV-20`):** Any graduated regression test, linter, or trace assertion MUST be verified to **fail** on the pre-fix commit/state and **pass** on the fixed HEAD.
3. Only if no mechanical check is possible, record `no_check_reason` explicitly marked **Rung 0**.
