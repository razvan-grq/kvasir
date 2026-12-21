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

Use the same shell and clone. Install the `codex` and `claude` CLIs on PATH. The [example configuration](docs/examples/first-claim/kvasir.toml) assigns implementation to Codex and ownership to Claude. Claude plans and reviews on `claude-opus-5-6` at high effort, and implements on `claude-sonnet-5-6` at high effort when a role routes implementation to it. Codex uses its CLI defaults. Only Codex runs in this first sweep. **Live calls can incur charges and send repository content to the provider.** Use a disposable repo with no secrets, check your budget and authenticate Codex before the live step.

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

Use `kvasir usage` to see which provider calls started, which returned an outcome and what each provider reported.

```sh
kvasir usage
kvasir usage --stm STM-0001
kvasir --json usage --stm STM-0001
kvasir --json usage --identity --stm STM-0001
```

Each attempt has a start record. A missing outcome means completion is unknown. A rebuild creates another attempt under the same invocation ID. Check both the provider exit code and the adapter result. A successful process exit alone cannot confirm that a worker delivered its work.

Add `--identity` to compare the requested and reported models. For example, a launch can request `sonnet` and report `claude-sonnet-5-6`. The top-level attempt field `provider` retains its original meaning, the bus family. The identity view separates that actor from the CLI harness, the executor and the service supplying inference. A model name alone cannot identify the service, the exact weights or an independent reviewer.

Kvasir records the requested effort and whether a turn starts fresh, resumes or rebuilds a session. It fingerprints the prompt supplied to the adapter and the root-level `AGENTS.md` and `GUIDE.md` available in the launch directory. These SHA-256 values let you compare inputs. They cannot establish which files a provider read. Unavailable observations stay unknown. Keep these records local. Hashes can link repeated inputs.

The default view omits identity details. With `--identity`, missing metadata from older attempts remains unknown. Kvasir reports a served model only when a Claude result names a single [recognized model](internal/session/identity.go). New model IDs stay unknown until added to that list. Requested model names with unsupported display characters and values that match credential or session ID patterns are withheld.

The view distinguishes reported zeroes from missing counters. A v1 outcome has no usage data. A v2 outcome includes usage. A v3 outcome includes model observations and may also include usage. Check whether each observation is per-turn, cumulative or ambiguous. Adding these numbers across attempts can count the same work twice. A reported USD amount is the provider's observation. Kvasir does not estimate prices or calculate a bill.

The command reads `.kvasir/executions/` without taking bus or merge locks, changing files or starting providers. An initialized repository with no records returns an empty view. Missing `.kvasir/` exits with code 78. A corrupt record, orphaned outcome or unsafe directory entry exits with code 5. Preserve the affected files for inspection before retrying.

### Try a local model

The optional [Ollama probe](docs/examples/ollama/README.md) runs a fixed synthetic request against a local server. It has no tools or bus role. It requires an installed model and a local-only backend.

## Current limits

- Built-in headless adapters cover Codex, Claude Code and Gemini via `agy`. The tested Claude Code version starts a new session when rework moves to another worktree. The brief and rejection report carry the context forward.
- The live run used macOS on Apple silicon. On Windows, the native CLI, offline demo and selected tests passed on GitHub Actions. Live Windows providers remain unverified and descendant process cleanup is unsupported.
- The watcher has automated recovery tests. A full multi-process crash during integration or landing still needs a live test.
- The [CI workflow](.github/workflows/ci.yml) defines Linux and Windows jobs for pull requests and pushes to `main` or `ci/**`. Reproduce the checks with [`sh scripts/ci-linux.sh`](scripts/ci-linux.sh) or [`bash scripts/ci-windows.sh`](scripts/ci-windows.sh) in Git Bash on Windows. The Windows script lists its test exclusions.

## Current priorities

The [roadmap](TODO.md) lists current work, the next steps and open items. Step 1 added CI, [offline interruption tests](cmd/kvasir/t1_interruption_test.go) and a documentation index. Step 2 added local execution records and the [usage view](#inspect-local-attempts-and-usage). Step 3 separates launch identity from observations and adds the standalone Ollama probe. Parked ideas and the evidence that would bring them back are in the [cold backlog](docs/COLD-BACKLOG.md).

## Repository guide

- [CLI](cmd/kvasir/) and [Go packages](internal/) implement the protocol, Git integration, watcher and provider adapters.
- The [documentation index](docs/README.md) says which documents describe current behavior and which are historical records or design background.
- [Protocol notes](docs/PROTOCOL-NOTES.md) describe assumptions and trade-offs. The [formal model](spec/tla/) includes the verification scripts.
- The [measurement format and validator](spec/measurements/README.md) support local trial records.
- [Workspace rules](AGENTS.md) describe how agents contribute to Kvasir.

## Why Kvasir?

In Norse mythology, the Æsir and Vanir created Kvasir together when they made peace. His wisdom came from both groups.
