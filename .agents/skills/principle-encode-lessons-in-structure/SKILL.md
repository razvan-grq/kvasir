---
name: principle-encode-lessons-in-structure
description: >-
  Apply during check graduation (KV-20), post-stall distillation, or whenever
  you catch yourself writing a prose rule or reminder a second time. Encode the
  rule structurally as a schema constraint, state-machine guard, linter, test,
  or TLA+ invariant instead of adding more markdown instructions.
license: MIT
metadata:
  source: https://github.com/backnotprop/pstack/blob/main/skills/principle-encode-lessons-in-structure/SKILL.md
---

# Encode Lessons in Structure

Adapted from `backnotprop/pstack` (MIT); pairs with `poka-yoke` and Kvasir `KV-20`.

When a bug, stall, or review correction recurs—or when closing an `escalated` stimulus under `KV-20`:

1. **Encode structurally first:** Turn the lesson into an executable test (failing pre-fix, passing post-fix — *thymic selection*), a type/schema constraint (Poka-Yoke Rung 1 *Control*), a CLI/linter assertion (Rung 2 *Warning*), or a TLA+ invariant.
2. **Prose is last resort:** Only if the lesson genuinely requires human/LLM judgment and cannot be checked mechanically, record a concise rule with a concrete example of the failure mode—and explicitly label it **Rung 0** (`no_check_reason`).

**Corollary:** If the fix is structural, ship *only* the structural fix rather than bloating prompts with reminders. *The instruction is the symptom.*
