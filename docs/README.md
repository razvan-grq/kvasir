# Kvasir documentation

Start with the [project README](../README.md): it covers the purpose, the offline demo, a first live claim and current limits. This index says what each document is for and whether it describes current behavior.

## Current behavior

Meant to match the code. Where they describe a check that is not built yet, they say so. If they disagree with the code or the [specification](../spec/PROTOCOL-V2.md), treat the code and the specification as authoritative and report the mismatch.

| Document | Use it for |
|---|---|
| [Worker playbook](WORKER-PLAYBOOK.md) | How owners, implementers, reviewers and operators work a stimulus: context files, claims and renewals, delivery, tiers, diagnostics, safe landing and recovery |
| [Protocol reading guide](PROTOCOL-GUIDE.md) | Find the rules, implementation and tests for a task, from claiming work to landing and recovery |
| [Protocol notes](PROTOCOL-NOTES.md) | Threat model, accepted trade-offs and daemon recommendations that sit beside the normative protocol |
| [Glossary](GLOSSARY.md) | Plain-English meanings of the terms used across the specification and docs. Its later sections also explain design-research vocabulary that is not part of current behavior |
| [Examples](examples/) | The first-claim configuration, objective and brief used by the README, and example context files |

The normative rules live in [`spec/`](../spec/): the [protocol](../spec/PROTOCOL-V2.md), the [TLA+ model](../spec/tla/) and the [measurement schema](../spec/measurements/README.md).

## Plans

| Document | Use it for |
|---|---|
| [Roadmap](../TODO.md) | Current work, next steps, open items and summaries of completed milestones |
| [Cold backlog](COLD-BACKLOG.md) | Parked ideas, each with the evidence that would bring it back |

## Historical records

Evidence from a specific run or candidate. These documents are not updated as the code changes. Some cite local evidence that is not in the repository.

| Document | What it records |
|---|---|
| [Step 3.5 verification](STEP-3.5-VERIFICATION.md) | Checks, regression coverage and the LF-004 live fixture for the Step 3.5 candidate, with the coverage gaps still open |
| [TLA+ report](TLA-REPORT.md) | The Step 2 model-checking run against protocol 0.1.2. Later model changes are in the history of [`spec/tla/`](../spec/tla/) |

## Design background

Design notes from before and during the first implementation. They explain where mechanisms and names came from. Terms, file names and behavior may differ from the current code; the playbook and the specification take precedence.

| Document | What it covers |
|---|---|
| [Architecture notes](ARCHITECTURE-V2.md) | Lessons from the earlier two-family prototype and the topology that led to the protocol |
| [Formal model](FORMAL-MODEL.md) | The set-theoretic and algebraic model behind the protocol, and the measurement fields it suggested |
| [Vocabulary](VOCABULARY.md) | Biology, manufacturing and systems analogies, and which mechanisms were adopted |
