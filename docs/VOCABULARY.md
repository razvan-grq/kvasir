# Where the ideas came from

> **Design background.** This lists the sources behind Kvasir's mechanisms and the ideas that are not built. The [protocol](../spec/PROTOCOL-V2.md) defines current behavior. See the [documentation index](README.md).

Early design notes borrowed ideas and names from biology, manufacturing and distributed systems. The useful ideas stayed. The borrowed names did not, because a plain description is easier to understand. The original notes are in the Git history: `git show 18e0aa3:docs/VOCABULARY.md`.

Name things after what they do. If a comparison helps, explain the mechanism first.

## Built

| What Kvasir does | Rules | Idea borrowed from |
|---|---|---|
| Offers a task again when its worker disappears | `KV-14`, `KV-15` | Leases in distributed systems |
| Refuses results from a worker that lost its claim | `KV-13`, `KV-22` | Fencing tokens in distributed systems |
| Returns the existing task when the same request arrives twice | `KV-11` | Idempotent requests |
| Limits how much work each family holds | `KV-12` | Kanban limits, bulkheads in ships |
| Starts urgent, short work first | `KV-12` | Cost of delay in product development |
| Waits longer after each failed attempt, then sets the task aside | `KV-15` | Backoff and dead-letter queues |
| Pauses new work so an overloaded bus can recover | `KV-16` | Circuit breakers |
| Always reviews risky paths | `KV-07` | Code owners, pain reflexes |
| Lets several small findings add up to a review | `KV-07` | How nerve cells add up signals |
| Requires a review when a change is large | `KV-07` | Small batches in lean manufacturing |
| Lets any family stop the bus | `KV-08` | The stop cord on a production line |
| Checks changed files against the declared scope | `KV-10`, `KV-17` | Declaring intent before acting |
| Asks a different family to review | `KV-11`, `KV-18` | Independent inspection |
| Runs checks that are kept outside the repository | `KV-06`, `KV-19` | Holdout data in statistics |
| Refuses to land anything that failed its checks | `KV-19` | Machines that stop on a defect |
| Records time, tokens, size and rework for each delivery | `KV-25` | Process measurement |

## Good practice, not enforced

- Turn a lesson into a test, lint rule or type instead of a reminder. The new check must fail on the broken version and pass on the fixed one.
- Give a worker everything it needs in the brief: files, rules, the failing test and constraints.
- Look at the real diff and logs, not only at an agent's summary.
- After a failure, ask what let it happen, not which agent did it.
- Treat a process change as an experiment. Say what should improve, then check.

<a id="not-built"></a>

## Not built

These wait for evidence that they are needed. See [adaptive routing](COLD-BACKLOG.md#cs-05) in the cold backlog and the [design model](FORMAL-MODEL.md#ideas-that-are-not-built).

- Choose families from past results.
- Pair reviewers who miss different bugs.
- Stop raising a finding that was already accepted.
- Mark evidence as outdated when the code it covers changes.
- Replay past events on a schedule and propose new checks.
- Remove playbooks and rules that nobody uses.
- Limit new work by the number of open findings.
- Act on a metric only when it moves outside its normal range.

## Where the comparisons stop working

A factory makes many copies of one design. Software makes one copy of many designs. Ideas about waiting and batch size carry over. Reducing variation in *what* is built does not.

Machines in a factory are predictable and agents are not, so independent checks matter more here.

## Further reading

- Donald Reinertsen, *The Principles of Product Development Flow* (2009): batch size, queues and cost of delay
- Taiichi Ohno, *Toyota Production System* (1978): stopping on defects and limiting work in progress
- W. Edwards Deming, *The New Economics* (1993): why reacting to every result makes a process worse
- Nathan Bronson et al., *Metastable Failures in Distributed Systems* (HotOS 2021): overload that outlasts its cause
