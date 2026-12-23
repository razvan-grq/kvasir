---
name: self-orchestration
description: Split one family's Kvasir assignment across that family's own native subagents without changing who owns the handoff. Use when an implementer, reviewer or owner considers delegating exploration, mechanical edits or test runs to smaller models, or when writing a brief that allows it.
---

# Self-orchestration inside one family

**Status: draft revision 2 after one Codex review, not yet referenced from AGENTS.md.**

Kvasir coordinates families. Each family coordinates its own workers. The bus fences `kvasir` calls by holder and epoch (`KV-13`, `KV-21`). It cannot tell a subagent from the session that spawned it, and it cannot fence filesystem writes. This skill keeps ownership, lease and review semantics intact while letting the supervising session spend its strongest model only where it matters.

For a claimed handoff, the **supervisor** is the worker session bound to the assignment the adapter's claim returned. A **subagent** is a model session the supervisor delegates to. Test and build processes are not subagents. A subagent acquires no claim, lease, bus capacity or review budget.

## Decide whether to delegate

Follow the session, repository and assignment instructions first. Where delegation is authorized and no narrower limit applies, the supervisor chooses.

Delegate when it clearly cuts cost or elapsed time:

- repository exploration and locating precedent
- an independent investigation with a narrow question
- mechanical edits against a decided design
- regression test, race, lint and build runs

Keep with the supervisor: architecture, ambiguous decisions, coordination, the final diff review and final verification.

Work solo when a brief would be longer than the task, when the pieces share files, or when you would re-read everything the subagent read. No subagent starts its own subagents. Prefer independent work that can run alongside yours, and count the time spent briefing, waiting and verifying.

Reserve time in the wake for final verification, any required commit, the report and delivery. Drop optional work that would put those at risk.

## Boundaries

1. **Only the supervisor talks to the bus and the shared context.** Subagents run no `kvasir` command. On an owner wake there is no claim or worktree: follow the owner workflow in the worker playbook, and give helpers no bus authority.
2. **Only the supervisor stages, commits and manages the branch.** Subagents edit files or return findings.
3. **Writes stay inside the handoff's `write_scope`** under `KV-10`, in the assigned worktree. Reading relevant repository files is fine. Assign disjoint files across every concurrent editor, the supervisor included. A verifier or tiebreaker adds only new files under `verify.test_paths` within its scope, and an empty scope permits no writes (`KV-17`). Never merge integration into a rework branch.
4. **Subagents live and die with the claim.** Bind each one to the current assignment and worktree. Renew on real progress, never through a keepalive. When a renewal fails or ownership is lost, cancel every subagent and its running commands at once and exit. Stop and join all subagents before final verification, commit, delivery, release, failure or escalation. Never carry one into another claim or rework epoch.
5. **Vendor isolation still applies** (`KV-02`). No subagent reads or writes another vendor's private directory.
6. **Use only models of the claimed family, through that family's own authorized CLI.** Never use a subagent to get around family eligibility or review exclusions (`KV-11`). The second review of a complex change (`tiebreak`) comes from another vendor than the author, and is finished before its reviewer reads the first report. Work with another family goes through Kvasir. If you cannot tell which family a model belongs to, work solo.
7. **Review independence covers subagents.** Give a review subagent the source, acceptance cases, review brief, baseline, delivered diff and relevant tests in a context free of implementer rationale. Check inherited conversation history as well as the prompt. If you cannot isolate it, review solo. The supervisor examines the evidence and decides the verdict.
8. **Verify against the final state.** After every editor has stopped, inspect the complete delivery diff and rerun yourself the checks the delivery or verdict rests on. Checks that ran while files were still changing are preliminary. Claim only the evidence those final checks support (`KV-09`).
9. **Give a subagent only the permissions its assignment needs**, inside what the supervisor is allowed. Never enable a blanket permission bypass in an unattended run. Do not widen writable directories, tools or approval rights. If the restrictions cannot be kept, work solo.

After delivery, release, failure or loss of ownership, stop at once. The supervisor stays responsible for the whole delivery.

## Size the model to the work

Where the CLI lets you choose, pick the lowest tier that reliably meets the assignment. Take the model and effort for each tier from your family's `[families.<id>.tiers]` in `kvasir.toml` on the target branch. `KVASIR_TIER` says which tier kvasir launched you at. Never give a subagent a higher tier than your own. Where a tier is not configured, pick the smallest model that follows instructions reliably and record it.

| Work | Tier |
|---|---|
| Search, file location, running checks, summarizing logs | 1 |
| Bounded implementation or test writing against a clear design | 2 |
| Design, trade-offs, conflict resolution, final review | 3, in the supervisor |

Follow [repository-familiarization](../repository-familiarization/SKILL.md) before assigning files. Give each subagent the goal, the applicable repository guidance, its permitted paths, the constraints and what a finished answer looks like. Leave out context it does not need.

## Record what ran

Add this to the existing delivery report. Do not create a separate artifact, and never include transcripts, credentials or raw session identifiers. Use `unknown` for anything the CLI does not expose.

```text
subagent 1: tier <n> · <model> · effort <level> · <purpose> · <write paths or read-only> · <outcome> · <elapsed> · <usage or unknown>
supervisor: <checks rerun on the final state> · <boundary exceptions or none> · usage <includes subagents | excludes | unknown>
```

The subagent lines are what the supervisor observed. The boundary statement is the supervisor's attestation. Nothing in the report or the diff proves who edited a file or what a subagent was shown.

## Provider notes

A row describes one probe. Before unattended use, qualify the exact CLI version, launcher, permission policy and session mode of the run in a disposable repository: actual spawning, context isolation, cancellation and permission confinement. Test resumed sessions if the run resumes. Missing model selection or usage accounting is a separate limitation, not a blocker.

| Family | Mechanism | Probe |
|---|---|---|
| Claude Code 2.1.353 | Agent tool with a model per call. Custom agents through `--agents`. Headless JSON output lists usage per model under `modelUsage`. | 2026-12-20, headless, default tools: a Sonnet session ran one Haiku subagent and usage was split by model. A launcher that restricts `--tools` must include the Agent tool. Isolation, cancellation and the pilot launcher were not tested. |
| Codex CLI 0.179.0 | `codex exec --subagents --json` requests subagent tools for a new local thread. Check `codex features list` and the thread's settings: legacy `multi_agent=false` can suppress the tools, and `multi_agent_v2` can override `--no-subagents`. | 2026-12-20, headless, default sandbox: one spawn observed, with `collab_tool_call` and `sub_agent_activity` events in the JSONL. Not tested: choosing a subagent's model or effort, whether turn usage includes subagents, isolation, cancellation, any restricted launcher. |
| Gemini through `agy` 1.6.1 | `agy agent` lists agents and `--agent` selects one. | Not probed. `agy` also lists other vendors' models, so boundary 6 applies. |

## When a brief allows subagents

Say so in the assignment, name any limit on count or model size, and repeat boundaries 1, 2 and 4. In a comparative run the brief must state the delegation policy either way. Silence is not a policy there.

## Measuring the effect

Declare the delegation policy before execution, and record it separately from what was actually used, zero spawns included. Compare by declared policy. Report end-to-end wall time apart from summed agent time, and never count subagent usage twice or treat a missing value as zero. Attempts that end without a delivery report still count. The full rules for a comparison belong in the measurement plan, not here.
