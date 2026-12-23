# Glossary

Plain meanings for the terms used in the [protocol](../spec/PROTOCOL-V2.md) and the [documentation](README.md). The protocol has the exact rules.

## In short

You give a request to one AI family. That request is a **stimulus**, and the family becomes its **owner**. The owner writes the work as a **handoff**. A family **claims** it, works in its own copy of the repository and **delivers** a commit. Risky or large changes get a review from another vendor's model. Then the owner **lands** the commit: Kvasir merges it, runs the checks and moves the target branch only if they pass.

## Work and people

- **Family:** a named participant that owns, implements or reviews work, such as `claude`, `gemini` or `codex`. Two families can use the same vendor, for example one that Kvasir launches and one that you run yourself.
- **Vendor:** who makes a family's model, such as `anthropic` or `openai`. You declare it in `kvasir.toml`, and Kvasir does not check it. A complex change needs its second review from another vendor (`KV-11`). Vendors do not read each other's private folders (`KV-02`).
- **Tiers 1 / 2 / 3:** cost and effort levels inside a family. Tier 1 is fast and cheap, tier 2 does everyday building, and tier 3 handles hard problems. `kvasir.toml` names the model and effort for each (see [the playbook](WORKER-PLAYBOOK.md#model-and-effort-per-tier)).
- **Stimulus:** a request that starts work, such as a prompt, a failed build or a bug report. Its ID looks like `STM-0001`.
- **Stimulus owner:** the family that opened the stimulus. Only the owner can assign its work, ask for rework or land it (`KV-01`).
- **Slice:** one bounded change with a declared list of files. Each stimulus has exactly one (`KV-11`).
- **Handoff:** the record of one task. Its `kind` is `implement`, `verify` (the first review) or `tiebreak` (the second, which decides).
- **Capability:** a label for a type of work. `kvasir.toml` lists which families may take it and in what order (`KV-12`).
- **Bus:** the shared state in `.kvasir/`, which every family reads and changes through the `kvasir` command.
- **Watcher:** `kvasir watch`. It wakes a family when there is work for it and does not use a model itself.
- **Worktree:** a Git feature that checks out a branch into its own folder. Each claim gets one, so families do not overwrite each other's files (`KV-05`).
- **Holdout:** checks kept outside the repository, so an implementer does not write code just to satisfy them (`KV-06`).

## Modes

- **`cruise`:** the normal mode. A review is needed only when a trigger applies, such as a risky path or a large change (`KV-07`).
- **`strict`:** every implementation needs a review.
- **`incident`:** new work and landings stop until a person runs `resume`. Any family can start it with `halt` (`KV-08`).

## Claims and time

- **Lease:** a claim with a time limit. If the worker disappears, the lease ends and another family can take the task (`KV-14`).
- **Renew:** ask for more time. The number of renewals and the total time are limited.
- **Epoch (`claim_epoch`):** a number that goes up with every claim. If a slow worker returns after someone else took the task, its old number is refused. This is also called a **fencing token** (`KV-13`).
- **Sequence (`seq`):** a counter that orders all events. Correctness never depends on clocks (`KV-04`).
- **Backoff:** a wait before a failed task is offered again. It doubles each time (`KV-15`).
- **Question (`asked`):** a worker stopped because the task was unclear. The task waits until its owner or a person answers, then goes back to the queue (`KV-26`).
- **Dead-letter queue (`dlq`):** where a task goes after too many failed attempts (`KV-15`).
- **Drain and `reset`:** a pause in new claims and assignments while running work finishes. It helps when timeouts and retries keep causing each other. The protocol calls that state **metastable** (`KV-16`).
- **Dedupe key:** a label that makes a repeated `delegate` call return the existing handoff (`KV-11`).
- **Work-in-progress limit (`max_wip`):** how many tasks a family can hold at once (`KV-12`).
- **WSJF (weighted shortest job first):** the order for waiting tasks. Urgency divided by expected duration, highest first (`KV-12`).

## Files and locks

- **Lock:** a file that only one process can hold at a time. `bus.lock` protects short state changes. `merge.lock` makes landings run one after another (`KV-03`).
- **Atomic write:** write a temporary file, then rename it. Readers see the old file or the new one, never half of each.
- **Compare-and-swap (CAS):** change a value only if it is still what you last saw. `land` uses it to move the target branch.
- **ABA problem:** a value changes and changes back, so it looks as if nothing happened. Epochs prevent this, because they only go up.

## Delivery, review and landing

- **Write scope and read scope:** the files a task may change, and the files it relies on. The bus refuses a delivery that changed anything outside the write scope (`KV-10`, `KV-17`).
- **Evidence:** how a worker knows that something is true. `fidelity` says how real the check was, and `permanence` says what keeps it true (`KV-09`).
- **Finding:** a problem reported with a delivery or review, marked `low`, `medium` or `high`.
- **Complex and simple changes:** a change is complex when it hits any review trigger, such as a risk path or a size limit, or when its owner says so (`KV-07`). Everything else is simple.
- **Gate:** the rule that decides whether a delivery needs a review and who can give it. See [who must review a change](FORMAL-MODEL.md#who-must-review-a-change).
- **Rework:** the owner sends a delivery back for another round.
- **Land:** merge the change onto the current target, run the checks and publish exactly the commit that passed (`KV-19`).
- **Settled, escalated:** the two ways a stimulus ends. It landed, or it needs a person.

## Specification and testing

- **`MUST`, `SHOULD`:** `MUST` is a hard requirement. `SHOULD` is a strong default that needs a reason to break (RFC 2119).
- **Normative:** text that sets binding rules. Everything in `docs/` is non-normative.
- **TLA+ and TLC:** a language for describing how a system can behave, and a tool that tries every possible order of events in a small version of it.
- **Safety:** nothing bad happens, such as two families holding one task.
- **Liveness:** something good eventually happens, such as waiting work being picked up.
- **Weak fairness:** an assumption used for liveness. A step that stays possible is taken at some point.
- **Partial order:** a ranking where some pairs cannot be compared. Evidence has two scales, so one item can be better on one scale and worse on the other. **Join** takes the higher value on each scale.
- **Lexicographic order:** compare the first value, and look at the next only when they are equal, like words in a dictionary.
- **Dershowitz–Manna order:** a way to show that work ends even when one task creates others, as long as each new one is smaller. The protocol uses both orders to show that a stimulus cannot loop forever. See [why a stimulus always ends](FORMAL-MODEL.md#why-a-stimulus-always-ends).
- **Absorbing or terminal state:** a state that nothing leaves, such as `settled`.
- **Mutation control:** break one rule on purpose and confirm that a test notices.
- **Property-based test and fuzzing:** run code with many generated inputs to look for broken rules.
- **Deterministic simulation test (DST):** run the bus with a simulated clock and planned failures, so that a bug repeats exactly.
- **Trace:** the recorded events of a run. `kvasir` can check a trace against the protocol (`KV-25`).

## Measurement

- **First-pass yield (`first_pass`):** the share of changes that land without rework.
- **Correlated misses:** two reviewers overlooking the same bugs. See [choosing a reviewer](FORMAL-MODEL.md#choosing-a-reviewer-with-different-blind-spots).
