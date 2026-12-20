# review-comparison/v1

## Sampling and controls

After the pilot, track 60 distinct tasks across six projects. Select 25 of those tasks for controlled comparisons before seeing implementation quality. Balance projects and risk groups, rotate family assignments and retain failed attempts. Review cumulative results at 15, 30, 45 and 60 completed or stopped tasks. Keep baseline, fixture, pilot and external replication cohorts separate.

Record expected difficulty, module count, impact, sensitive paths, specification availability and prospective risk. Set a consequential-miss tolerance (fraction of tasks) and a common follow-up window in days before opening the candidate. Keep the same candidate, plan, acceptance checks, test environment, deadline, tools and brief across arms. Run reviewers in fresh isolated sessions without implementation discussions or peer reports. Collect all reports before applying fixes.

| Strategy | Reviewers for work implemented by A | Allocation |
|---|---|---|
| same_pair | Two independent sessions of the same A model | Half each |
| mixed_pair | One session each from B and C, both external to A | Half each |
| higher_effort | Same A model, one session at higher reasoning effort | Full |
| external_pair | Optional control with two B sessions, holding B model and effort constant | Half each |

Choose one total cap per strategy in incremental USD or aggregate worker milliseconds. Include all retries and subagents. If spend cannot be measured, use time across all arms. Elapsed wall time differs from aggregate worker time when sessions overlap. Record actual consumption and overruns. Never infer zero marginal cost from a subscription. Keep fixed subscription fees separate in the private journal. Record unavailable arms explicitly. Do not substitute another strategy without labeling it.

One complete comparison requires comparable results for the three primary arms on one candidate. Retain incomplete and over-budget arms in reporting and separate them from matched estimates. Use the first preselected candidate per task for the primary comparison. Evaluate changes in planning family separately on matched work. Preserve KV-11 and KV-18 eligibility and gates throughout.

## Recording conventions

- Record time in integer milliseconds. Use run totals once, including child usage where available. Never sum totals and execution details together. Mark partial coverage when child consumption is missing. Cached tokens are a subset of input where known. Keep incomparable provider token definitions separate.
- For review-only comparisons charge the review phase only. Track shared implementation once in a delivery run. For full workflow trials measure assignment to completion or stop, logging preflight and cleanup separately in the journal. Assign overlapping operator time once. Split coordination from engineering decisions.
- Use blind for independent initial reviews isolated from peer verdicts and solution rationale. Use shared_evidence for reverification with common prior reports, partial for known exposure and unknown when independence cannot be established. A role summary can describe historical data but cannot establish full budget compliance.
- Blind adjudicators to provider labels when practical. Merge only claims with the same underlying cause and applicable correction. Preserve raw heading counts, normalized findings and unique topics separately. Priority indicates remediation urgency. Mark consequential independently for demonstrated impact on correctness, safety, completion or a required acceptance criterion.
- Confirm via reproduction or independent adjudication. Reject only with counterevidence. Leave disputed claims unresolved. A fix, deferral or implementer agreement alone never confirms validity. Check the original candidate for validity and the revised candidate for fix effectiveness. Record later discoveries even when no reviewer raised them.

## Analysis

1. Group by project, risk, task type and candidate before matching arms. Report task counts, completions, failures, missing observations, medians and ranges. Include failed attempt costs in spend per accepted task.
2. Count each confirmed defect once per strategy. Credit both reviewers for a shared discovery, record intersection and unique contributions, and separate coverage or setup observations from implementation defects. Report rejected and unresolved counts. Precision is confirmed divided by confirmed plus rejected. Leave zero denominators undefined.
3. For each candidate, establish a common reference set from adjudicated claims, identical holdouts and later checks within the follow-up window. Count a miss only if the defect existed on that candidate and the strategy did not identify it. Report candidates with at least one consequential miss divided by candidates with completed follow-up. Unobserved misses remain possible.
4. Calculate reviewer agreement over jointly assessed cases with the same prespecified labels. Keep unverified cases visible. Record changes in readiness and remediation separately. Report how often each strategy alone catches a confirmed issue and the reverse contrast.
5. Compare paired outcomes within projects before pooling. Disclose missing providers, platform differences, incomplete budgets and repeated tasks. Keep routing manual. These sample targets do not establish precision for rare failures or authorize reducing mandatory review.
