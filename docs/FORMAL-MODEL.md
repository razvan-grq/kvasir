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

A stimulus has one implementation task. That task has a fixed number of rounds. Each round allows at most one review and one tiebreak. Each task can be offered again only a few times, and each claim can be renewed only a few times.

Compare these counters like the digits of an odometer that only runs down. A new round resets the smaller counters, but the number of rounds left has dropped. Every step moves the odometer down, so it must reach the end.

Ending is not the same as making progress. A bus that does nothing would also never loop. That is why `KV-24` is a separate rule.

## Evidence has two scales

One list from weak to strong did not work. A manual check on a live server and an automated test with a fake server are good in different ways, and neither beats the other. So evidence records two things (`KV-09`):

| Question | Values, from weak to strong |
|---|---|
| How real was the observation? (`fidelity`) | `none`, `read`, `reproduced`, `live` |
| What keeps it true? (`permanence`) | `none`, `manual`, `automated`, `runtime` |

A delivery must meet the minimum on both scales. When two requirements apply, the stricter value on each scale counts.

A reproduced failure also outweighs an opinion. If a reviewer rejects with a reproduced failure, a tiebreak based only on reading cannot overrule it (`KV-18`).

## When a second family must review

In `cruise` mode, any one of these triggers a review (`KV-07`):

- the change touches `kvasir.toml` or a path in `risk_paths`
- it contains a binary file
- it is a rework round
- it exceeds the line or file limit
- the running score of reported findings reaches the threshold

`strict` mode reviews every implementation.

### The running score

Each capability has a score. A delivery first shrinks the old score by a fixed ratio, then adds points for each finding the worker reported. A rejected review adds points too. A required review sets the score back to zero.

With the defaults (low 10, medium 40, threshold 40, half kept each time):

- One medium finding is enough.
- Four low findings in one delivery are enough.
- One low finding per delivery is never enough, because the score stays below 20.

**Open question:** is the score worth keeping? The other triggers are plain yes-or-no checks and are easier to explain. Before changing `KV-07`, check how often the score alone has triggered a review.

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
| Is the review score useful? | Findings, severity and which trigger caused the review | Findings yes, trigger no |
| Which family suits which work? | Outcome per delivery, family and capability | Yes |
| Do two reviewers miss the same bugs? | Several reviews of one change, with confirmed bugs | Only partly |
| Are changes the right size? | `setup_ms`, `slice_files`, `slice_loc`, `first_pass` | Yes |
| Do branches wait too long? | `branch_age_s` | Yes |
| What does a landed change cost? | `wall_ms`, `tokens_in`, `tokens_out` | Yes, when the worker reports it |
