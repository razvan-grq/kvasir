---
name: stpa-control-audit
description: >-
  Run a clean-room Systems-Theoretic Process Analysis (STPA) safety audit on
  multi-agent coordination protocols, control loops, or CLI verbs. Identifies
  system losses, hazards, control-loop feedback gaps, process-model divergence,
  and all four Unsafe Control Action (UCA) categories per command verb.
license: MIT
metadata:
  methodology: Clean-room Kvasir skill grounded in Nancy G. Leveson & John P. Thomas, STPA Handbook (MIT, 2018). Zero third-party skill text copied.
---

# STPA Control-Structure Safety Audit

Grounded in Nancy Leveson's STAMP/STPA methodology (*STPA Handbook*, MIT, 2018).

Traditional fault analysis asks *"which component broke?"* In multi-agent systems, catastrophic failures routinely happen when **every component works as coded**, because a controller issued a valid command based on a **stale or incomplete process model** of reality (e.g., an expired lease, unmerged peer edits to read files, a blind cooldown window, or self-reported evidence).

Use this skill before freezing a protocol spec (`spec/PROTOCOL-V2.md`), before writing a TLA+ model, or during a complex multi-family stall post-mortem (`CAST`).

## Step 1 — Pin Losses ($L$) and System Hazards ($H$)

Keep both lists small (3–6 items) and concrete. For a multi-agent repo bus:
- **Losses:** (`L-1`) unverified or broken code lands on `target_branch`; (`L-2`) valid finished work is silently clobbered or lost; (`L-3`) unattended run wedges indefinitely or burns unbounded budget; (`L-4`) vendor isolation or holdout secrecy leaks across families.
- **Hazards:** controllable system states that lead to a loss under worst-case environment conditions (e.g., `H-1`: two actors mutate overlapping write scopes or advance a ref without fencing; `H-2`: slice touching risk paths settles without independent cross-family verification; `H-3`: active stimulus has zero enabled progress transitions outside `incident`).

## Step 2 — Map the Control Structure & Process Models

For every controller (`bus`, `stm.owner`, `implement` worker, `verify`/`tiebreak` worker, `watch` daemon, `human`), list:
1. **Control Actions (verbs)** it can issue.
2. **Process Model** (what it *believes* to be true when acting: e.g., `expected_head`, `claim_epoch`, `evidence`, `tried_families`, `bus.mode`).
3. **Feedback / Sensors** updating that model—and **where feedback can lag, drop, or be spoofed** (self-declared fields vs. bus-computed git/exit-code facts).

## Step 3 — Build the `Verb × 4 Unsafe Control Actions` Matrix

Evaluate **every** command verb across all four STPA UCA columns. Every non-empty cell must cite the exact hazard `[H-x]` and the enforcing constraint `[KV-xx]`:

| Control Action (Verb) | 1. Not Provided (causes hazard) | 2. Provided When Unsafe | 3. Wrong Time or Wrong Order | 4. Stopped Too Soon / Applied Too Long |
|---|---|---|---|---|
| e.g., `claim`, `renew`, `deliver`, `expire`, `settle`, `rework`, `land`, `halt`, `resume`, `reset` | When is omitting this action hazardous? (e.g., `expire` never runs when no watcher is up; `verify` never triggered because of a gate blind window) | Under what state/context does running this verb cause a hazard? (e.g., `settle` after `halt` landed mid-test; `deliver` modifying existing assertions in `verify`) | What happens on early, late, concurrent, or out-of-order arrival? (e.g., zombie worker `deliver`s at `epoch 1` after `epoch 2` claimed; `land` runs after `target_branch` moved) | What happens if held/repeated too long or cut short? (e.g., infinite `renew` loop; infinite `claim -> release` or `land` retry livelock; lease cut short by laptop sleep) |

*Rule:* Do not write "N/A" until you actively try to construct a hostile scenario for that cell.

## Step 4 — Trace Causal Scenarios & Classify Constraint Rungs

For every UCA uncovered in Step 3:
1. **Identify the Process-Model Flaw:** Why would the controller think the action was safe? (e.g., clock skew across CLI invocations, inherited env vars exposing holdouts, stale `tested_commit`, race between `merge.lock` release and `bus.lock` acquisition).
2. **Derive a Testable Requirement (`KV-xx`)** and rank its enforcement on the `poka-yoke` ladder:
   - **Rung 1 (Control):** structurally impossible via lock order, fencing token, CAS, `--diff-filter=A`, or schema.
   - **Rung 2 (Warning):** immediate rejection or runtime isolation check with explicit error.
   - **Rung 3 (Detection):** caught downstream by `integration_cmd`, `holdout_cmd`, `verify`, or `events.jsonl` trace validator.
   - **Rung 0 (Prose only):** flag as a known residual limitation—never claim Rung 0 prevents a hazard.
3. **Export to TLA+ / Tests:** Turn high-severity UCAs into explicit TLA+ safety/liveness invariants or failing-mutation controls for `audit-state-machine`.
