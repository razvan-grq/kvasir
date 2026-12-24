# A three-family Kvasir round

This opt-in example uses a separate clone, or a worktree of a checkout you already have, with a local `candidate` branch. The [launcher](../../../scripts/launch-scoped) runs on macOS with Python 3.9+ and Git 2.47.3 or later. The [configuration](kvasir.toml) requests these assignments.

| Role | Model requested | Effort | Capacity |
|---|---|---|---|
| Owner | Codex, GPT-6.3 Astra | high | One owner turn at a time |
| Implementer | Gemini Helium via agy (`gemini-helium-high`) | high | Up to two disjoint claims |
| Verifier | Claude Opus 5.6 | high | One fresh review at a time |
| Second review of complex changes (`tiebreak`) | Codex, GPT-6.3 Astra | xhigh | Fresh session, shares Codex capacity |

Check the signed-in model catalog before a live run, especially the Gemini ID with `agy models`. The table records requests. The CLI or account can reject a model or return a different one.

## Offline rehearsal

From the repository root with Go 1.27.5 and dependencies available, run the following.

```sh
GOWORK=off GOTOOLCHAIN=go1.27.5 python3 scripts/test-launch-scoped.py
```

The test puts stand-ins for all three providers and the linter in disposable directories. It exercises the real launcher, lint wrapper, watcher, Git and Go tests. It checks four independent stimuli sharing a target, both reviews of each change, normal landing and a simulated lint failure on the combined patch. The failed run must leave the target unchanged and wake the owner to escalate the out-of-scope defect. None of the runs calls a model.

## Prepare a separate checkout

Start from a trusted checkout. Use a fresh shell and stop on error. Keep this shell for the round. The following commands do not start a watcher.

```sh
set -eu
umask 077
unset KVASIR_REPO
export GOWORK=off GOTOOLCHAIN=go1.27.5
src=$(pwd -P)
run=$(mktemp -d)
run=$(cd "$run" && pwd -P)
mkdir "$run/bin"
CGO_ENABLED=0 go build -trimpath -o "$run/bin/kvasir" ./cmd/kvasir
go build -modfile=tools/go.mod -o "$run/bin/golangci-lint.real" github.com/golangci/golangci-lint/v2/cmd/golangci-lint
install -m 500 scripts/scoped-lint "$run/bin/golangci-lint"
install -m 500 scripts/launch-scoped "$run/bin/launch-scoped"
mkdir "$run/hooks"
install -m 500 scripts/commit-msg "$run/hooks/commit-msg"
if command -v xcrun >/dev/null; then
    gitbin=$(xcrun --find git)
    export PATH="$(dirname "$gitbin"):$PATH"
fi
export PATH="$run/bin:$PATH"
KVASIR_RUNNER_SHA256=$(shasum -a 256 "$run/bin/kvasir" | cut -d ' ' -f 1)
export KVASIR_RUNNER_SHA256
git init -q -b candidate "$run/repo"
cd "$run/repo"
git fetch -q "$src" HEAD
git checkout -q -B candidate FETCH_HEAD
git config core.hooksPath "$run/hooks"
cp "$src/docs/examples/self-hosted/kvasir.toml" .
cp "$src/docs/WORKER-PLAYBOOK.md" GUIDE.md
git add kvasir.toml GUIDE.md
git commit -qm "chore(ci): configure isolated self-hosting round"
git switch -q -c operator
kvasir init --branch candidate
tools="$run/repo/.kvasir/go-env"
mkdir -p "$tools" .kvasir/drafts
cp -R "$(go env GOROOT)" "$tools/go"
export PATH="$tools/go/bin:$PATH" GOROOT="$tools/go" GOENV=off GOTOOLCHAIN=local
export GOMODCACHE="$tools/mod"
go mod download
install -m 500 "$src/scripts/scoped-lint" "$run/bin/go"
export GOPROXY=off
export GOCACHE="$run/repo/.kvasir/go-build/supervisor"
export GOLANGCI_LINT_CACHE="$run/repo/.kvasir/go-lint/supervisor"
golangci-lint run ./cmd/... ./internal/...
kvasir doctor --setup
printf 'Run directory %s\n' "$run"
```

### Start from a checkout you already have

The run can also live in a worktree of an existing checkout, including a submodule. Your checkout stays on its branch. In the commands above, replace everything from `git init` to `git config core.hooksPath` with this.

```sh
checkout=/path/to/your/checkout
git -C "$checkout" worktree add -q -b candidate "$run/repo" HEAD
cd "$run/repo"
git for-each-ref --exclude=refs/heads/kvasir > "$run/refs-before"
```

Then use `git switch -q --detach` instead of creating the `operator` branch. Leave `core.hooksPath` alone, because the worktree shares its Git settings with your checkout. The hooks of your checkout apply to the workers' commits.

The worktree also shares branches and tags with your checkout, and the sandboxes do not always stop a worker from moving them. After the run, list what changed.

```sh
git for-each-ref --exclude=refs/heads/kvasir | diff "$run/refs-before" -
```

Only `candidate` and branches you changed yourself should appear. `refs-before` has the old commit of each branch. The commit with `kvasir.toml` stays on `candidate`, so put only the accepted changes on your own branch.

### Before the first live run

Before a live dispatch, follow the [preflight](../../WORKER-PLAYBOOK.md#5-least-privilege-headless-setup--preflight). Check fresh and resumed turns in a disposable fixture, including Git staging, scoped commits, report publication and denial of a write outside the run. Check quotas. Keep `candidate` free in every worktree.

Run the package checks inside a fresh reviewer turn with a test file present. The launcher sets separate `GOCACHE` and `GOLANGCI_LINT_CACHE` directories per family under `.kvasir`. The [Go and lint wrapper](../../../scripts/scoped-lint) uses the prepared toolchain. Go keeps its home alongside each family's cache for the lifetime of the run. Go tests inherit the sandbox's temporary directory, which must be outside any Git checkout for demo isolation. Lint uses a temporary home and scratch directory inside the run for each invocation. This keeps Go subprocesses away from home-directory telemetry files. Run `golangci-lint run` and `go test` without inline environment overrides. A permission refusal or missing tool leaves the check unverified.

The launcher locks Claude worker trees and verification trees before starting the provider so Git cannot partially delete them during delivery. The supervisor retains them for inspection. After landing, save evidence and follow the [workspace cleanup rules](../../../AGENTS.md). Only release the launcher's own lock after the provider has stopped and the tree is confirmed safe to remove. Preserve unrelated locks, unique files and uncertain paths. Never force removal.

## Owner instructions

Set `KVASIR_ACTIVE_STM` in the watcher's environment to the exact stimulus ID. Open it with `--actor codex`. Publish the source and each brief before delegation. Use a non-login shell to preserve the prepared PATH. The integration command verifies its worktree and invokes both wrappers directly, even when a login shell puts a different Go first. Kvasir supplies `KVASIR_REPO` on owner wakes. For manual landing in this example, export `KVASIR_REPO="$run/repo"` in the prepared shell first.

Include the following review policy in the owner instructions.

- Delegate implementation to Gemini. Give concurrent claims disjoint scopes. When `kvasir --json status` shows `requires_verify` as true for a delivery, delegate a verification, which goes to Claude in a fresh session. When it settles, publish a `tiebreak` brief and delegate the second review, which goes to a fresh Codex session. Otherwise land the change. The gate requires both reviews for changes under `risk_paths`, over 400 lines or 8 files, binary files and rework rounds. KV-07 has the full list.
- After a rejection by the second reviewer, send its list back to Gemini for rework. A second opinion can be advisory outside the bus, with the same revision and acceptance cases. Give the reviewer the diff before any rationale or prior verdict. Record assistance in the trial notes.
- Target the original implement handoff with both reviews. Codex does its own review first, then reconciles it with Claude's and proposes one list of issues and fixes. Its verdict decides under KV-18. The owner and the second reviewer share a model family and recorded decisions.
- Give each review a new test file of its own next to the code as write scope, with its handoff ID in the name. For example, pass `--write internal/session/clamp_H-0002_test.go` for `H-0002` and `--write internal/session/clamp_H-0003_test.go` for `H-0003`. A folder such as `internal/session/**` is refused, because `verify.test_paths` in this example covers only its test files. Each reviewer also puts its handoff ID in the names of the tests it adds, so that both land together.
- Require the reviewer to run lint with their tests present. Integration lints the combined patch before running tests. Inspect `kvasir status` after landing even on exit 0. A recorded `failed_land_base` means the merge or checks failed. Use the evidence for rework, and never retry unchanged or bypass the gate.
- Land only on the local candidate branch. Record the landed commit, checks and interventions. Keep the fixture setup commit out of the product branch when importing accepted changes.

## Four independent stimuli

The example defaults to one active stimulus. For four tasks that can each start from the same commit, change `max_active_stimuli` to `4` in the isolated copy of kvasir.toml before committing the setup. Keep the existing family limits. Give the single watcher a list of the exact IDs, for example

```sh
export KVASIR_ACTIVE_STM=STM-1,STM-2,STM-3,STM-4
```

The launcher accepts one to four distinct IDs without spaces or wildcards. Open each stimulus as Codex, publish its own source and brief, and delegate its implementation before starting the watcher. Use globally unique handoff IDs and draft names. Give the owner a separate assignment and review scope for each stimulus. Keep the write scopes disjoint, including review files. If one task needs an API or fixture from another, land the prerequisite first.

The watcher can run two Gemini implementations, one Claude review and one Codex turn (as owner or second reviewer) concurrently. Other work waits for capacity. Landings run one at a time. Each merges its stimulus into the current target and tests the result once, on top of everything that landed before it. Inspect each stimulus separately and confirm every expected change survives in the final target.

## Mixed implementation and review

The default configuration above still assigns the same roles to every stimulus. To vary them, set `ROUTES` in the disposable launcher copy **before pinning it**, with an implementer and a first reviewer for each active stimulus. Both must be Gemini or Claude, and they can be the same family. For example, `ROUTES = {"STM-1": ("claude", "gemini"), "STM-2": ("gemini", "claude")}` swaps the roles for two independent tasks. Configure both families for both roles in the target branch, set the implementation and review tiers, and exclude all other families on each delegation. Routes only validate the selected worker. They cannot change which task the bus claims. Codex still gives the second review, so it cannot give the first one or implement.

Each review starts fresh. A returning Claude implementer can resume after rework or an answered question. When Claude reports that the exact conversation is missing in the new worktree, the adapter rebuilds the session once from the published context. Inspect both attempts with `kvasir usage --identity`. An interrupted turn with a retained claim is a separate recovery decision. The offline rehearsal checks a rejection, a lost session and one rebuilt delivery using stand-ins.

## Optional focused integration

The sample configuration runs every `cmd` and `internal` test at each landing. When developing Kvasir itself, the operator can opt in to [integration-focused.sh](../../../scripts/integration-focused.sh) for a shorter local pass. It lints the whole project, compiles all `cmd` and `internal` tests and runs only the named tests, uncached.

Before committing the setup and dispatching work, install the helper next to the pinned wrappers. This keeps it outside every worker's write scope.

```sh
install -m 500 "$src/scripts/integration-focused.sh" "$run/bin/integration-focused"
```

Then replace `integration_cmd` in the isolated copy of kvasir.toml. This example selects the owner, wake timeout and hung provider regressions.

```toml
integration_cmd = ["sh", "-ec", '''
exec "${KVASIR_REPO:?}/../bin/integration-focused" \
    TestOwnerCrashAfterFailedLand TestOwnerWatchStopJoinsActiveWakes \
    TestHungWakeRetriesAreBounded TestWakeTimeoutEvidenceFromRealProcess TestWakeTimeoutKillsDescendants \
    TestHungProviderProcessIsKilled TestHungWorkerLeavesLeaseToSweep
''']
```

Each argument is an exact top-level test name, not a pattern. The command fails on an empty selection, a missing, failed or skipped test, a lint error or a package whose tests do not compile. A skipped subtest does not fail it. Name the tests for the behavior each stimulus changes, including new ones once they are on the target branch. The selection applies to every stimulus in the round.

A focused pass says nothing about the tests it left out. Keep the full default for changes to bus transitions, locking, Git integration, shared fixtures or dependencies, and whenever the affected tests are unclear. Before promoting to `main`, always run the complete CI suite on the exact combined commit. No focused result replaces it.

To compare timings, run both commands on the same commit in `$run/repo/.kvasir/integration-worktree` while no landing is running. Repeat each one and compare the later runs, when the build and lint caches are warm.

```sh
export KVASIR_REPO="$run/repo"
time "$run/bin/integration-focused" TestOwnerCrashAfterFailedLand TestHungWakeRetriesAreBounded TestHungProviderProcessIsKilled
time sh -ec '"$1/golangci-lint" run ./cmd/... ./internal/... && "$1/go" test -count=1 -tags nosync ./cmd/... ./internal/...' sh "$run/bin"
```

Check the helper itself offline with `python3 scripts/test-integration-focused.py`.

## Permission boundaries

The launcher checks the pinned runner, active stimulus, role, context and working directory, and that each worker's worktree belongs to the same repository as `RUN/repo`. It refuses Git overrides such as `GIT_DIR` in the environment. Claude can also read `RUN/bin` and `RUN/hooks`. It supports the project and Kvasir worktrees under its `.kvasir/worktrees`. Each family gets a separate Go build cache. There is no per-command list. The [Codex approval reviewer](https://developers.openai.com/codex/agent-approvals-security) and [agy auto mode](https://antigravity.google/docs/sandbox/?tab=cli) can approve requests beyond their sandboxes. [Claude's Bash sandbox](https://code.claude.com/docs/en/sandbox-setup) must start and permits sandboxed commands automatically. No provider gets a blanket bypass flag.

The checks establish where a turn starts. The project root includes the shared bus and sibling worktrees. Provider settings can still deny commands, and these options do not guarantee isolation from other files or network access. The worker's assigned write scope still applies. Use a separate VM for untrusted code or if strict host isolation is required. Keep credentials, private state and unrelated repositories out of the clone.
