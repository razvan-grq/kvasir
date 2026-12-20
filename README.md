<p align="center">
  <img src="docs/assets/kvasir-dark.png" alt="Kvasir" width="160" />
</p>

# Kvasir

**When is a team of AI agents actually better than one?**

Kvasir is a local-first, vendor-neutral coordination and measurement framework for AI-assisted software engineering. Agents from different model families coordinate through a formally specified protocol. They share task briefs, implement changes in isolated Git worktrees, and review each other’s work independently.

**Kvasir is still a prototype.** We’re [gathering evidence](spec/measurements/methodology-v1.md) to see how different approaches to planning, implementation, and review affect software quality, time, cost, and human oversight.

## What’s working today

In a [live test on macOS](docs/STEP-3.5-VERIFICATION.md#4-live-fixture-result-and-remaining-coverage-gaps), three agents, each from a different provider, completed a task in a disposable Git repository without human intervention after delegation. A reviewer caught a deliberately incomplete patch with a failing test. The implementer fixed it, a fresh review session approved it, and the task owner landed the change locally. Tests on a clean copy passed.

That run showed that agents can handle rejection and rework on their own under those conditions. We don’t yet know whether a team catches more consequential defects than a single agent working with the same budget.

## How it works

- **Assign work.** Any participating family can own a task. The owner defines the objective, acceptance checks and permitted files, then delegates work. You configure which families can take which roles.
- **Run workers.** The local Go CLI tracks assignments in `.kvasir/`. The watcher wakes headless workers and retries failed launches. Workers claim time-limited leases, renew them as they make progress, and commit changes in separate Git worktrees.
- **Share context.** Agents exchange [source snapshots, briefs and reports](docs/examples/context/) without reading each other’s private session files. Reviewers start fresh and examine the task and diff before the implementer’s rationale.
- **Review and land.** The owner can request rework or a tiebreaker. When the required reviews and checks pass, `settle` integrates the change and `land` advances the local target branch. Publishing remains a separate decision.

The [frozen protocol](spec/PROTOCOL-V2.md) defines the coordination rules. [TLA+ model checks](docs/TLA-REPORT.md) cover safety and liveness in a bounded model. The [implementation verification report](docs/STEP-3.5-VERIFICATION.md) records the separate Go and live CLI checks.

## Explore the prototype

With Git and Go 1.27.5 or later, run these commands from the repository root to inspect the CLI without starting any agents.

```sh
go run ./cmd/kvasir help
go run ./cmd/kvasir version
```

For a live trial, start in a disposable repository and read the [worker playbook](docs/WORKER-PLAYBOOK.md). You’ll need to configure `kvasir.toml`, authorize the provider CLIs, check their permissions, and test fresh and resumed sessions.

**Before landing**, switch off the target branch in every worktree, including the primary checkout. Keep it free until `land` finishes.

### Current limits

- Built-in headless adapters cover Codex, Claude Code and Gemini via `agy`. The tested Claude Code version starts a new session when rework moves to another worktree. The brief and rejection report carry the context forward.
- The live run used macOS on Apple silicon. Windows cross-compilation passed. Windows runtime behavior remains unverified, and cleanup of descendant processes is unsupported there.
- The watcher has automated recovery tests. A full multi-process crash during integration or landing still needs a live test.

## Repository guide

- [CLI](cmd/kvasir/) and [Go packages](internal/) implement the protocol, Git integration, watcher and provider adapters.
- [Protocol notes](docs/PROTOCOL-NOTES.md) describe assumptions and trade-offs. The [formal model](spec/tla/) includes the verification scripts.
- The [measurement format and validator](spec/measurements/README.md) support local trial records.
- [Workspace rules](AGENTS.md) describe how agents contribute to Kvasir.

## Why Kvasir?

In Norse mythology, the Æsir and Vanir created Kvasir together when they made peace. His wisdom came from both groups.
