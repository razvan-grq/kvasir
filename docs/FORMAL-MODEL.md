# Design model

> **Design background.** This explains the reasoning behind the protocol and the ideas that were left out. The [protocol](../spec/PROTOCOL-V2.md) defines current behavior and the [worker playbook](WORKER-PLAYBOOK.md) shows how to use it. See the [documentation index](README.md).

A formula or model stays in this document only if it does at least one of these:

- A test or model checker can prove it wrong.
- Its parameters can be measured from `events.jsonl`.
- It predicts something we can check.

The original, more mathematical version is in the Git history: `git show 18e0aa3:docs/FORMAL-MODEL.md`.

## What the protocol guarantees

The [TLA+ model](../spec/tla/) checks these for small configurations.

| Guarantee | How it works | Rules |
|---|---|---|
| One worker holds a task at a time | Every claim raises the task's `claim_epoch`. A call with an old number is refused | `KV-13`, `KV-21`, `KV-22` |
| A worker cannot hold a task forever | A lease can be renewed only a limited number of times and only up to a hard cap | `KV-14` |
| A stimulus cannot loop forever | Every step uses up something limited (see below) | `KV-23` |
| Waiting work gets picked up | Holds if a healthy eligible family exists and the bus is not halted | `KV-24` |
| Nothing untested lands | `land` publishes exactly the commit that passed the checks | `KV-19` |

### Why a stimulus always ends

A stimulus has one implementation task. That task has a fixed number of rounds. Each round allows at most two reviews. Each task can be offered again only a few times, its workers can ask only a few questions, and each claim can be renewed only a few times.

Compare these counters like the digits of an odometer that only runs down. A new round resets the smaller counters, but the number of rounds left has dropped. Every step moves the odometer down, so it must reach the end.

A question is the one step that can wait for a person without a time limit. The stimulus stays open until somebody answers or escalates it (`KV-26`).

Ending is not the same as making progress. A bus that does nothing would also never loop. That is why `KV-24` is a separate rule.

## Evidence has two scales

One list from weak to strong did not work. A manual check on a live server and an automated test with a fake server are good in different ways, and neither beats the other. So evidence records two things (`KV-09`):

| Question | Values, from weak to strong |
|---|---|
| How real was the observation? (`fidelity`) | `none`, `read`, `reproduced`, `live` |
| What keeps it true? (`permanence`) | `none`, `manual`, `automated`, `runtime` |

A delivery must meet the minimum on both scales. When two requirements apply, the stricter value on each scale counts.

A reproduced failure also outweighs an opinion. If a reviewer rejects with a reproduced failure, a second review that reproduced nothing cannot overrule it (`KV-18`).

## Who must review a change

Kvasir calls a change **complex** if any one of these is true (`KV-07`):

- it touches `kvasir.toml` or a path in `risk_paths`
- it contains a binary file
- it is a rework round
- it exceeds the line or file limit
- the bus is not in `cruise` mode
- the owner marked it with `kvasir delegate --complex`

| Change | Reviews needed to land |
|---|---|
| Complex | Two. The second comes from another vendor and decides |
| Simple, with `review_small = true` | One, from any family, including the author's |
| Simple | None. You can still ask for one |

With `max_unverified_files = 0`, every delivery that changes a file is complex.

A complex change is reviewed in this order (`KV-11`, `KV-18`):

1. **First review** (`--kind verify`). Any family in `verify` gives it, in a fresh session. The author's family can, so Claude can review what Claude wrote.
2. **Second review** (`--kind tiebreak`). A family of another vendor does its own review first. It then opens the first report, checks each finding and publishes one list of issues with proposed fixes. Its verdict decides, with one exception: it cannot approve over a reproduced failure unless it reproduced its own result.
3. **Decision.** The owner lands the change, or sends it back with that list. A reworked change is complex, so it gets both reviews again.

The bus works out who may not give the second review. Comparing family names is not enough, because one vendor can have several families. So each family states its `vendor` in `kvasir.toml`, and the bus notes the author's vendor when the work is claimed. It checks that vendor against the current `kvasir.toml` whenever a family claims the second review, so a configuration change in between cannot let the same vendor in.

Three limits remain:

- The vendor is what you declare, not something the bus can check.
- The bus cannot tell whether a review ran in a fresh session, or whether the second reviewer finished before looking at the first report. Reviews that `kvasir watch` launches do run in fresh sessions. The second one is not told how the first ended until it runs `kvasir context first-review` with its own findings.
- If the other vendor already gave the first review, it can give the second one too. The order comes from your role lists. For Claude first and Codex second, set `verify = ["claude"]` and `tiebreak = ["codex"]`. Codex cannot give the second review of its own changes, so if it also implements, list another vendor after it in `tiebreak`.

An owner can mark a change as complex but not as simple, because the owner is often also its author.

Reported findings do not affect this. An earlier version added them up into a running score. In recorded rounds no implementer reported a finding, so the score never added up to anything, and yes-or-no checks are easier to explain.

## Overload and retries

If tasks time out because families are busy, offering them again adds more work and causes more timeouts. The bus can stay stuck like this after the original cause is gone.

Three things prevent it: a limit on how often a task is offered again, a growing wait between attempts (`KV-15`), and a pause for new claims and assignments while running work finishes (`KV-16`).

## Working in parallel

Two changes can still break each other when they edit different files. One might rename a function that the other calls. It is hard to know every file a change depends on, so Kvasir does not try to prove that two changes are independent. It tests each change on top of everything that landed before it (`KV-19`).

This has a cost: landings run one at a time. If checks take ten minutes, six waiting changes take about an hour.

## Ideas that are not built

These need real outcome data first. The [cold backlog](COLD-BACKLOG.md#cs-05) says what would bring them back.

<a id="learning-which-family-to-use"></a>

### Learning which family to use

Today the order of families comes from `kvasir.toml`. It could instead be adjusted from results: after each delivery, move a family's score a small step toward the outcome. Two cautions:

- Always choosing the current best family means never learning about the others, so some work has to go to them.
- Changing the order after every single result mostly follows noise. Use small steps, or act only on clear changes.

<a id="choosing-a-reviewer-with-different-blind-spots"></a>

### Choosing a reviewer with different blind spots

Two reviewers help most when they miss different bugs. If each misses a bug with probability $p_1$ and $p_2$, and $\rho$ is how strongly their misses are correlated, both miss it with probability

$$p_1 p_2 + \rho \sqrt{p_1 (1 - p_1)\, p_2 (1 - p_2)}$$

If each misses 30% of bugs, both miss 9% when their misses are unrelated and about 26% when $\rho = 0.8$. A second reviewer who thinks like the first adds little.

Measuring $\rho$ needs several reviewers on the same change and bugs that were confirmed independently.

### Finding the right size for a change

Large changes hide bugs. Very small ones spend most of their time on setup: creating the worktree, loading context and building. Making setup faster is what makes smaller changes worthwhile.

### Limiting new work by the slowest step

Adding families does not help when landing or human review is the slowest step. It only makes the queue longer. Limits on active stimuli and on work per family cover part of this today (`KV-12`, `KV-23`).

## What to measure

| Question | Data needed | In `events.jsonl` today? |
|---|---|---|
| Which review triggers are useful? | The trigger for each review and what the review found | Findings yes, trigger no |
| Which family suits which work? | Outcome per delivery, family and capability | Yes |
| Do two reviewers miss the same bugs? | Several reviews of one change, with confirmed bugs | Only partly |
| Are changes the right size? | `setup_ms`, `slice_files`, `slice_loc`, `first_pass` | Yes |
| Do branches wait too long? | `branch_age_s` | Yes |
| What does a landed change cost? | `wall_ms`, `tokens_in`, `tokens_out` | Yes, when the worker reports it |
