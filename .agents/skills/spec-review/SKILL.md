---
name: spec-review
description: >-
  Review protocol and format specification documents (such as spec/PROTOCOL-V2.md)
  using the Apache Iceberg spec-review discipline: requirements and valid states
  instead of procedures, precise RFC 2119 wording (no MAY), one source of truth
  per rule, consistent terminology, explicit invalid-input rejection, and minimal
  spec diffs.
license: Apache-2.0
metadata:
  source: https://github.com/apache/iceberg/blob/main/.agents/skills/spec-review/SKILL.md
  adaptation: Scoped from Apache Iceberg format/*.md to Kvasir spec/*.md while preserving rdblue's SPEC-1.1..SPEC-8.2 checklist verbatim.
---

# spec-review

Adapted from Apache Iceberg's `spec-review` skill (Apache-2.0), distilled from Ryan Blue's (rdblue) 1,406 review comments on specification documents (2019–2026).

**Scope:** normative specification text under `spec/*.md` (e.g., `spec/PROTOCOL-V2.md`). Exploratory design provenance, analogies, and parked ideas belong in `docs/` (`GLOSSARY.md`, `VOCABULARY.md`, `FORMAL-MODEL.md`, `COLD-BACKLOG.md`, `PROTOCOL-NOTES.md`), not in normative spec sections.

Governing principles:
- "The job of the spec is to be clear, not painfully exact. … Being concise aids clarity."
- "We're not describing behavior, we are setting requirements for behavior."
- "The spec should not state how you can go from one state to another, it defines what valid states are."
- "Over-specifying often leads to conflicts and is something that we avoid." / "We can always add it later."
- "It's always better to have fewer options. … Remember that making this more complicated makes it harder to implement correctly!"

## How to run the review

1. Read every touched section of `spec/*.md` **in full**, plus every rule ID (`KV-xx`) or table it cross-references. Many findings are "this is already stated in section X" or "this belongs in section Y".
2. Apply the core checklist (`SPEC-1.1`..`SPEC-8.2`) below to every normative section, table, and rule.
3. Verify that examples (config blocks, JSON types, formulas) match the normative field tables and rules with zero silent drift.
4. Report findings using the strict 1-line format under **Output** below.

## Core checklist

### 1. Requirements and valid states, not narrative
- [SPEC-1.1] **State what must be true, not how to get there.** Remove unnecessary step-by-step walkthroughs when an invariant on valid states or transitions states the requirement directly.
- [SPEC-1.2] **Separate protocol requirements from implementation internals.** State what a conforming bus/actor must guarantee (`CGO_ENABLED=0` static binary or file-lock semantics only where part of the system boundary), without prescribing internal package/variable names.
- [SPEC-1.3] **No unenforceable behavior in normative `MUST` rules.** Do not write `MUST` on self-reported or unobservable agent internals that the bus cannot validate; either enforce it mechanically at a boundary, label it as an audited actor claim, or make it a `SHOULD` recommendation.
- [SPEC-1.4] **No proposal framing, rationale, history, or "TBD" inside normative sections.** Keep deferrals and review history strictly in non-normative sections or `docs/` (or local `notes/`).
- [SPEC-1.5] **Don't specify what can't be defined or calibrated yet** (such as Wave C adaptive statistical formulas before telemetry exists). Log the inputs now and defer the mechanism cleanly.

### 2. Precise normative language
- [SPEC-2.1] **Use RFC 2119 keywords deliberately.** `MUST` is a hard requirement, `MUST NOT` is a prohibition, and `SHOULD` / `SHOULD NOT` is a labeled recommendation with valid exceptions. **Drop `MAY`**, because anything not prohibited is already permitted ("things that are not required are automatically 'may'"). Do not use "will" to define normative behavior.
- [SPEC-2.2] **One option only.** "A spec should not specify two options." Pick `null` or omission, one encoding, one lock order, one path source.
- [SPEC-2.3] **Omittable means optional.** If a config key or field can be omitted, state its exact fallback or `null` semantics once.
- [SPEC-2.4] **"must equal" only when validated.** Every `MUST` equality or containment check must name which transition validates it and what happens on mismatch.
- [SPEC-2.5] **Avoid "undefined" or "left to implementations".** Name the responsible actor (`bus`, `stm.owner`, `claimed_by`, `human`, `watch`) and exact failure mode.
- [SPEC-2.7] **Define invalid or unsupported input explicitly:** reject without state mutation vs. transition to `dlq` / `escalated`. If you write "reject", state that bus state and `seq` remain unchanged (or specify the exact recorded failure event).

### 3. Say it once, in the section that owns it
- [SPEC-3.1] **No restated definitions, formulas, or conclusions.** Cross-reference the owning `KV-xx` ID instead ("There shouldn't be two places to update").
- [SPEC-3.2] **Put each rule in the section that owns and enforces it:** storage/locking in §1, config/modes in §2, records/lattice/scopes in §3, queue/leases/fencing/transitions in §4, delivery/verification/settlement in §5, formal invariants in §6, telemetry in §7.
- [SPEC-3.4] **Reuse identical wording for parallel constructs** (`verify` and `tiebreak`; `settle` and `land`; `expire`, `fail`, and `release`).
- [SPEC-3.5] **Cross-reference by explicit `KV-xx` ID or named section**, never "see above" or "see below".

### 4. Compatibility & schema clarity
- [SPEC-4.1] **Every state mutation and persisted field has an explicit home.** No rule may reference an unstored variable (`v_a`, `last_now_ns`, `tested_commit`, etc.) unless it is either listed in §3's record table or explicitly marked *derived*.
- [SPEC-4.2] **Forward-compatible defaults.** Optional config blocks and nullable fields state their exact behavior when unset.

### 5. Terminology and naming
- [SPEC-6.1] **Use one term per concept, defined before use.** Never mix v1 bio nicknames (*lobe*, *impulse*, *nociception*, *homeostasis*) or undefined terms (*wave* when no wave record exists) into normative rules.
- [SPEC-6.2] **Consistent casing for keys and enums.** Field names (`snake_case` in Kvasir JSON/TOML) and enum literals (`"ready"`, `"claimed"`, `"delivered"`, `"settled"`, `"escalated"`, `"dlq"`) must match identically across config examples, §3 tables, §4 transitions, and §7 telemetry.
- [SPEC-6.3] **Specific types in serialization tables** (`uint64`, `int64`, `int`, `bool`, `string`, `string | null`, `string[]`, never vague "number" or "timestamp").
- [SPEC-6.4] **Disambiguate shared field names** (`stm.status` vs `h.status`; `stm.owner` vs `h.claimed_by`; `parent.delivered_commit` vs `v.delivered_commit`).

### 6. Structure, prose, and minimal diffs
- [SPEC-7.1] **Define records and domains first, then transitions and guards.**
- [SPEC-7.3] **Crisp prose:** no "we" or "I", no "(s)", no conversational filler, merge bullets that state one rule.
- [SPEC-8.1] **Minimal, surgical diffs** once a spec version is baselined—avoid gratuitous table re-padding or unrelated rewrites.

## Output

Report each finding on one line:

`SEVERITY | path:line | rule ID | problem (one sentence) | fix (one sentence)`

`SEVERITY` is `BLOCKING`, `SHOULD-FIX`, `NIT`, or `QUESTION`:
- `BLOCKING`: conflicting or ambiguous requirements, two options left open, unstored state referenced by a guard, unenforceable `MUST`, deadlock/termination hole, or broken example vs. schema.
- `SHOULD-FIX`: procedures instead of invariants, `MAY` or "will" in normative rules, restated/misplaced rules, undefined terminology.
- `NIT`: prose, formatting, minor naming polish.
- `QUESTION`: boundary assumptions requiring an explicit owner decision.

If there are zero findings, return `NONE`.
