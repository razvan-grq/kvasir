---
name: repository-familiarization
description: Learn how an existing project implements and tests a specific behavior. Use before scoping a change, assigning files, implementing or reworking code, or independently reviewing a patch for consistency with local conventions. Also use for a focused walkthrough of an unfamiliar module.
---

# Repository familiarization

Find where the change belongs, which local patterns to follow, and how to prove it works. Keep the investigation read-only and proportional to the task. For a walkthrough, stop after explaining what you found. For an implementation, continue with the assigned work.

## Follow the behavior

1. Start in the assigned checkout and module. Read applicable project and directory instructions, build configuration and relevant contribution guidance. When guidance is absent, use the code, tests and automation as evidence.
2. Trace one representative case from its caller or input through the decision being changed to its observable outcome. Locate the test that exercises it, or identify where a missing case belongs. For a bug, include the failure path.
3. Compare nearby **pre-existing** implementations and tests. Prefer the same responsibility in the same module. Check another example before treating a pattern as common. In a review, use the base revision to distinguish precedent from code introduced by the patch.

Stop when you can identify the owning code, a relevant precedent and a verification path. Expand the search only to resolve a material uncertainty. If authorized helpers are useful, one can locate examples while another compares alternatives. Ask for paths, symbols and counterexamples. Verify their conclusions in the source yourself. The same process works solo.

## Decide what fits

- Separate explicit requirements, observed patterns and local exceptions. When examples conflict, check the nearest maintained peers and the rules enforced by the build. Explain a consequential departure. Avoid copying a one-off workaround or expanding the assignment to reorganize unrelated code.
- Check vocabulary, file placement, public boundaries, data flow, state lifetime and error handling where relevant. Look for an existing extension point or helper before adding an abstraction. Choose names that describe behavior to someone unfamiliar with the ticket.
- Inspect how the project loads fixtures, shares setup, names cases and reports failures. Parameterize cases with the same contract when each failure stays identifiable. Keep different invariants clear. Preserve independent regression evidence when consolidating tests.
- Locate the focused check and the project's broader verification command. Check that test discovery includes new cases and that resources resolve in a clean checkout. Flag dependencies on local paths, private files, credentials or undeclared services. Distinguish checks you located from checks you ran.

## Apply the evidence

**Planning or delegation.** Inspect the module before fixing filenames or write scopes. Leave room to reuse an existing file or fixture. If independent reviewers need separate files, plan how to reconcile overlapping coverage after review. Give reviewers the behavior and constraints without prescribing a verdict.

**Implementation or rework.** Compare the final diff with the examples. Remove accidental duplication and explain choices that affect future maintenance. If the assigned scope excludes the natural home for a change, surface that conflict before editing outside it.

**Independent review.** Form your own view from the task, baseline, diff and tests before reading implementation rationale. Tie concerns to concrete examples and consequences. Distinguish correctness failures, maintenance costs and preferences.

Use the existing response, brief or report. A few sentences usually suffice. Name the relevant paths or symbols, the pattern they demonstrate, the resulting decision and any verification gap. No separate onboarding document is needed unless requested.
