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

The [protocol specification](spec/PROTOCOL-V2.md) defines the coordination rules. Version 0.1.3 is in review. [TLA+ model checks](docs/TLA-REPORT.md) cover safety and liveness in a bounded model. The [implementation verification report](docs/STEP-3.5-VERIFICATION.md) records the separate Go and live CLI checks.

## Run the offline demo

From a clean clone, use Go 1.27.5 and a Git version that supports `git checkout --end-of-options`. Git 2.47.3 works. Versions 2.39.5 and 2.43.0 fail when Kvasir reuses a worktree. The first build may download Go modules. With Git and Kvasir already on your PATH, just run `kvasir demo`. The demo needs no network, accounts or provider tools and spends no tokens.

```sh
# From the clone root, in a POSIX shell
export GOTOOLCHAIN=go1.27.5 GOWORK=off
CGO_ENABLED=0 go build -o bin/kvasir ./cmd/kvasir
export PATH="$PWD/bin:$PATH"
kvasir demo
```

The watcher sends simulated providers into real Git worktrees. Look for a failed greeting test, rejection, rework, fresh approval, the local `main` diff and `doctor: OK`. The trace is in the printed directory under `repo/.kvasir/events.jsonl`. Ctrl-C stops the run. After inspecting the result or a failure, remove only the printed `kvasir-demo-…` directory.

## Start one live claim

Use the same shell and clone. Install the `codex` and `claude` CLIs on PATH. The [example configuration](docs/examples/first-claim/kvasir.toml) assigns implementation to Codex and ownership to Claude. Only Codex runs in this first sweep. **Live calls can incur charges and send repository content to the provider.** Use a disposable repo with no secrets, check your budget and authenticate Codex before the live step.

```sh
unset KVASIR_REPO
src=$PWD
example="$src/docs/examples/first-claim"
trial=$(mktemp -d) && cd "$trial" || exit 1
git init -b main
git config user.name "Kvasir Trial"
git config user.email "trial@local.invalid"
cp "$example/kvasir.toml" .
cp "$src/docs/WORKER-PLAYBOOK.md" GUIDE.md
git add kvasir.toml GUIDE.md
git commit -m "Seed trial"
kvasir init --branch main
git switch -c operator
kvasir doctor --setup
```

Stop on any error. Keep `main` free in every worktree through landing. Setup checks committed configuration, executable paths, worktree access and branch availability offline. It leaves permissions and quota unknown. Follow the [worker playbook](docs/WORKER-PLAYBOOK.md#5-least-privilege-headless-setup--preflight) to scope access to this trial’s worktree, Git metadata, shared context, Kvasir commands and test. Avoid blanket permission grants.

The worker and the integration check both run `printf 'hello\n' | cmp - hello.txt` in a POSIX shell. This requires `cmp` on PATH and accepts exactly `hello` followed by one LF.

Publish the [objective](docs/examples/first-claim/source.json) and [brief](docs/examples/first-claim/brief.json) before delegation. These commands are still offline.

```sh
kvasir open --stm STM-0001 --actor claude
kvasir context publish-source --file "$example/source.json"
kvasir context publish-brief --file "$example/brief.json"
kvasir context check --stm STM-0001 --id H-0001 --kind implement
kvasir delegate --stm STM-0001 --id H-0001 --dedupe first --actor claude --kind implement --cap core --write hello.txt
kvasir status
```

When ready to spend tokens, run one sweep. The adapter claims the assignment. Do not claim it manually.

```sh
kvasir watch --once
kvasir status
kvasir session list
```

Check for `H-0001`, its epoch and worktree. Run the diff command printed by `status` and check for untracked files with `git -C <worktree> status --short`. A completed sweep alone does not confirm delivery. Stop here before another sweep wakes the owner. Ctrl-C cancels a running sweep. Wait for the watcher and workers to exit, inspect any outstanding claim and save useful changes before cleanup. Return with `cd "$src"`, verify `printf '%s\n' "$trial"` and remove only that disposable directory when finished.

## Inspect local attempts and usage

`kvasir usage` is a read-only view of durable attempt records under `.kvasir/executions/`. It does not modify repository files, acquire bus or merge locks, read session diagnostics, or invoke providers.

```sh
kvasir usage                        # Show all recorded attempts grouped by stimulus
kvasir usage --stm STM-0001         # Filter attempts to one stimulus
kvasir --json usage --stm STM-0001  # Structured JSON envelope on stdout
```

How to read the output:

- **Attempts vs. launches:** each attempt is one persisted start record; `started=true`, `false`, or `unknown` distinguishes whether the provider launched.
- **Provider exit vs. bus outcome:** `exit_code` (`unknown` or `none` when absent) is separate from `bus_outcome` (the adapter result code).
- **Unknown completion vs. missing usage:** an attempt with no outcome record shows `unknown_completion` (for example, an interrupted run). A `v1` outcome record shows `absent_v1`. Explicit `0` counters are preserved and distinct from `null`/omitted missing or unsupported counters.
- **Scope and billing limits:** counters are labeled `per_turn`, `cumulative_session`, `ambiguous`, or `unknown`. Kvasir does not sum token or USD grand totals across attempts or ambiguous scopes, does not infer model identity, and shows `reported_cost_usd` only when reported by the provider as an observation (not exact billing).
- **Errors and confinement:** an initialized repository without `.kvasir/executions/` prints an empty view. Missing `.kvasir/` exits `78`. Symlinks, unexpected files, orphan outcomes, and corrupt records exit `5` with safe diagnostics that omit raw record values and arbitrary filenames.

## Current limits

- Built-in headless adapters cover Codex, Claude Code and Gemini via `agy`. The tested Claude Code version starts a new session when rework moves to another worktree. The brief and rejection report carry the context forward.
- The live run used macOS on Apple silicon. On Windows, the native CLI, offline demo and selected tests passed on GitHub Actions. Live Windows providers remain unverified and descendant process cleanup is unsupported.
- The watcher has automated recovery tests. A full multi-process crash during integration or landing still needs a live test.
- The [CI workflow](.github/workflows/ci.yml) defines Linux and Windows jobs for pull requests and pushes to `main` or `ci/**`. Reproduce the checks with [`sh scripts/ci-linux.sh`](scripts/ci-linux.sh) or [`bash scripts/ci-windows.sh`](scripts/ci-windows.sh) in Git Bash on Windows. The Windows script lists its test exclusions.

## Current priorities

The [roadmap](TODO.md) lists current work, the next steps and open items. Step 1 added CI, [offline interruption tests](cmd/kvasir/t1_interruption_test.go) and a documentation index. The next planned step is to record executions and usage across runs. Parked ideas and the evidence that would bring them back are in the [cold backlog](docs/COLD-BACKLOG.md).

## Repository guide

- [CLI](cmd/kvasir/) and [Go packages](internal/) implement the protocol, Git integration, watcher and provider adapters.
- The [documentation index](docs/README.md) says which documents describe current behavior and which are historical records or design background.
- [Protocol notes](docs/PROTOCOL-NOTES.md) describe assumptions and trade-offs. The [formal model](spec/tla/) includes the verification scripts.
- The [measurement format and validator](spec/measurements/README.md) support local trial records.
- [Workspace rules](AGENTS.md) describe how agents contribute to Kvasir.

## Why Kvasir?

In Norse mythology, the Æsir and Vanir created Kvasir together when they made peace. His wisdom came from both groups.
