# Kvasir trial summaries

Use [trial-v1.schema.json](trial-v1.schema.json) for both internal and optional contributor measurements. [review-comparison/v1](methodology-v1.md) defines how to conduct and count trials. These records are observational. They never authorize actions or replace the frozen bus event log.

## Local workflow

1. Before work, assign opaque IDs and record the project, task and study plan. Keep local mappings to commits, model names, briefs, event ranges and report paths in an ignored private file. Freeze candidate and budget before showing a patch to reviewers.
2. Append complete records to local `notes/measurements/trials.jsonl`. A single recorder owns the file. Record failures before delegation too. Use the same schema for every project. Keep the narrative journal for decisions, provenance and any qualitative limitations.
3. Validate a self-contained stream with the offline [validator](validate.cjs). It uses Node.js with Ajv 8 available to Node. No change to the Go build is required.

```sh
node spec/measurements/validate.cjs spec/measurements/examples/s4-001.jsonl
node spec/measurements/validate.cjs notes/measurements/trials.jsonl
node --test spec/measurements/validate.test.cjs
```

To use the same locked Ajv version as CI, run this once from the repository root before the validator commands. Installation requires npm and access to the packages. Validation itself runs offline.

```sh
tools_dir=$(mktemp -d)
cp spec/measurements/package.json spec/measurements/package-lock.json "$tools_dir/"
(cd "$tools_dir" && npm ci --ignore-scripts --no-audit --no-fund)
export NODE_PATH="$tools_dir/node_modules"
```

## Wire format

UTF-8 without a BOM. One JSON object per line. End each record with LF. No comments, blank lines, duplicate object keys or extra properties. Emit every field listed for that record. Use `null` for unknown measurements and zero only for observed zero. Use `skipped` for a deliberate omission, `unavailable` for an unavailable arm or check, `unverified` for missing evidence and `failed` or `fail` for an observed failure.

Every row has a fresh `id`, a `type`, `schema = kvasir/trial/v1` and `methodology = review-comparison/v1`. Change the schema version for incompatible field changes. Change the methodology version independently for changed sampling, budgets or scoring. Each released schema explicitly lists valid pairings.

| Record | Unit and identity |
|---|---|
| project | Project snapshot under a contributor ID. Reuse across tasks. Cohort identifies whose projects supplied the data. |
| task | One objective within a project. Rework, repeats and multiple reviewers share the task ID. Study distinguishes baselines, fixtures, pilot, local sample and external replication. |
| run | One attempt at one strategy on a candidate within a task. Same patch shares a candidate ID across arms. New patch gets a fresh ID. Number attempts from 1. Capture environment, available families, outcome and totals. |
| execution | One role invocation, including retries. Use role_summary when history only supports aggregate participation. Never count that summary as an invocation. Model is an opaque ID for the observed model and version. CLI version is separate. |
| finding | One normalized claim per execution and topic. Reuse defect_id for independent claims about the same issue. Raw report heading counts belong to execution.raw_findings. For later_test, operator or holdout discoveries, execution_id may be null. |
| adjudication | Append a full decision snapshot per defect, starting at revision 1. Keep the implementer response, independently established validity, remediation and regression attribution separate. Highest revision wins as of the cutoff. |
| check | One retest result per run, defect and execution. A null execution_id records the reconciled result. Preserve disagreement and separate repeated runs. |

References point to earlier rows. A defect begins at its first finding and stays within the task. IDs are random 128-bit values rendered as 32 lowercase hex digits. Generate with a random UUID stripped of separators. Keep contributor, project, task, candidate, model and defect mappings stable within the study. Never derive them from paths, names, credentials or commit hashes.

## Boundaries and privacy

Construct summaries from the allowlist. Keep raw events, exact timestamps, repository and session IDs, prompts, filenames, URLs, source, explanations, credentials and private lookup files local. Export only an inspected, self-contained selection with fresh consistent identifiers for a new sharing audience. The cohort describes provenance, so preserve it on export. Combinations of metadata may still identify contributors. These are pseudonymous records.

The validator checks schema shape and selected cross-record invariants. It cannot establish consent, randomness, completeness, duplicate keys lost during JSON parsing, genuine independence or correct experimental design. No uploads, collector or telemetry service are enabled. See [CS-15](../../docs/COLD-BACKLOG.md#cs-15).

## First example

[S4-001](examples/s4-001.jsonl) is the same sanitized baseline used internally. Do not concatenate the example with the internal copy. The task was manually coordinated on macOS. Five candidate revisions cover initial review, reverification, scoped review, targeted retest and acceptance for a disposable fixture. The fourth run also includes a separate follow-up review by Claude on that candidate. The single-reviewer designation refers to the prescribed retest. Role summaries preserve observed participation without guessing invocation counts.

The original 19 topics include one coverage issue. Follow-ups bring the full history to 33 topics. The six scoped checks moved from four passes to six, with ten cases passing at acceptance. The last outcome is fixture_ready. Subsequent live fixtures, unrelated commits and the SDK pilot are outside this example. Missing effort, cost, token counts and model identifiers remain null. The 60-task denominator excludes this baseline.
