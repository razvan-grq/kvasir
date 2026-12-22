# Kvasir v2 Architecture Notes

> **Design background.** Written before or during the first implementation and not kept in step with the code. The [worker playbook](WORKER-PLAYBOOK.md) and the [protocol](../spec/PROTOCOL-V2.md) describe current behavior. See the [documentation index](README.md).

> Synthesized from the lessons of milestones 1–2 of the earlier `jkscli` two-family prototype and design discussions on 2026-12-18.

## What Worked in v1 (`jkscli/cross-agent/`)
- Zero-dependency atomic handoff files (`temp -> os.replace`) + `flock` locking + claim TTL & renewal (`renew`).
- Strict vendor isolation (`.claude/` and `.gemini/` never touch each other).
- Append-only JSONL telemetry (`events.jsonl` — 51 real transitions recorded).
- Independent second model family caught genuine security & contract bugs the builder missed.
- Explicit per-file ownership avoided merge conflicts when both sides ran in parallel.

## What Felt Wrong in v1
1. **Watcher terminals burned LLM tokens just to summarize a 20-line file** and relied on the human to relay it to the orchestrator.
2. **Synchronous REST ping-pong:** Most impulses were "stop and check my homework", leaving one side idle while waiting.
3. **One shared working tree:** Forced lockstep turns instead of independent parallel delivery.
4. **Hardcoded to 2 families (`antigravity` / `claude`)** and `jkscli` paths/model names.

---

## v2 Topology: N Families + Symmetrical Front Door + Capability Bus

```text
                      ┌─> [Family A: Gateway + internal team] (worktree A)
  You / CI ─> Stimulus│
              Owner   ├─> [kvasir capability bus] ──> [Family B: Gateway + team] (worktree B)
              (any 1) │
                      └─> [kvasir capability bus] ──> [Family C: Gateway + team] (worktree C)
```

### 1. Gateway vs. Internal Family Team
- **Gateway (1 per family, lean context):** Sits directly on the `kvasir` bus, woken by a zero-LLM watcher/daemon. Routes incoming/outgoing handoffs, tracks worktrees, and enforces budgets/failover. Never fills its context with 40 source files.
- **Internal Planner + Subagents (inside each family):** Handles planning, Tier 1/2/3 fan-out, coding, and testing inside its own isolated worktree. Cross-family traffic stays coarse-grained (*"deliver slice X with tests green"*).

### 2. Symmetrical Stimulus Owner
- Whichever family receives an external stimulus becomes the **Stimulus Owner** (`stimulus_id: STM-NNN`).
- It splits larger work into several stimuli of one slice each, keeps those matching its strengths in-family, and fires async `delegate` handoffs for those better suited to other families.
- **Only the Stimulus Owner lands** a finished worktree branch on the target branch—preventing N-way merge chaos.

### 3. Capability-Based Routing & Ranked Failover
- Handoffs specify either `to: <family>` or `capability: <tag>` (e.g., `wide-refactor`, `adversarial-audit`, `spec-design`, `ci-packaging`).
- Repo/global config maps each capability to a ranked list of families (e.g., `[claude, codex, gemini]`).
- If Family #1 is offline, rate-limited, or its claim TTL expires, the bus automatically re-offers the handoff to Family #2 with an incremented `claim_epoch` fencing token.

### 4. Autonomous Delivery by Default, Escalation Only on Stall
- **Normal path:** `Stimulus -> Split & Delegate -> Autonomous Worktree Delivery -> Stimulus Owner Integrates -> Quiescent`.
- **Exception path ("check my homework"):** Triggered only when a family fails to converge within its round budget, hits an ambiguity, or touches a mandatory high-risk path (`nociception` / CODEOWNERS-style).
- **3-family tiebreaker:** If Family A stalls and Family B disagrees (or also stalls), Family C can act as a bounded tiebreaker before escalating to the owner.
- **Post-stall learning:** Every escalated/stalled resolution distills a durable check (lint rule, test, spec invariant, or playbook cue) so the failure doesn't recur.
