# Step 3.5 (A–C) Verification Evidence & Cross-Family Review Handoff

> Scope: `TODO.md` Step 3.5 **Sections A–C** only. **Section D** (`GR-24`, `GR-42`..`GR-44`, `GR-35`, `GR-31`) remains separate and untouched. **Step 4** has not started. `spec/PROTOCOL-V2.md` (`0.1.2`, frozen) and `events.jsonl` wire schema are unchanged.

## 1. Installed Provider CLIs (Read-Only Probe)

| Family | Binary Found | Version | Verified Headless Session Flags |
|---|---|---|---|
| `codex` | `~/.local/bin/codex` | `codex-cli 0.179.0` | `exec --json <prompt>` / `exec resume --json <session_id> <prompt>` (never `--last`) |
| `claude` | `~/.local/bin/claude` | `2.1.353 (Claude Code)` | `--print --output-format json --session-id <uuid> <prompt>` / `--resume <session_id>` (never `--continue`) |
| `gemini` | `~/.local/bin/agy` *(standalone `gemini` not installed)* | `1.6.1` | `--print --output-format json --add-dir <wt> <prompt>` / `--conversation <id>` (never `--continue`) |

## 2. Automated Verification Commands & Results

- `go tool -modfile=tools/go.mod golangci-lint run ./...` → **`0 issues.`** (`gocyclo <= 10`, `gofumpt`, `gocritic`, `perfsprint`, `prealloc`, `exhaustive`, `revive`, `staticcheck`)
- `go tool -modfile=tools/go.mod govulncheck ./...` → **`No vulnerabilities found.`** (`go1.27.5 darwin/arm64`)
- `CGO_ENABLED=0 go build ./... && GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./...` → **`exit 0`**
- `CGO_ENABLED=0 go test -cover ./...` →
  - `cmd/kvasir`: `55.6%`
  - `internal/brief`: `68.6%`
  - `internal/bus`: `69.7%`
  - `internal/model`: `75.0%`
  - `internal/session`: `74.9%`
  - `internal/watch`: `67.0%`
  - `internal/worktree`: `68.6%`
- `go test -race ./...` → **`PASS`** (all 7 packages, `0` races)

## 3. Failure-Scenario Coverage Matrix (Section C)

| Scenario | Test Location | Result |
|---|---|---|
| Slow/hung wake does not block sweeps or other families | `internal/watch/watcher_test.go` `TestWatcherAsyncNonBlockingRetryAndOwnerRecovery` | `PASS` |
| Duplicate wakes deduped while in-flight / succeeded | `TestWatcherAsyncNonBlockingRetryAndOwnerRecovery`, `TestWatcherWakeGraceAndOwnerAndAlerts` | `PASS` |
| Failed wake retries with bounded backoff, logs actionable exhaustion hint, fails over after `wake_grace_s` | `TestWatcherAsyncNonBlockingRetryAndOwnerRecovery` | `PASS` |
| Stale `bus.json` `LastNowNs` on quiet bus (`GR-19`) | `TestWatcherWakeGraceAndOwnerAndAlerts` | `PASS` |
| Deterministic virtual-clock `Run` shutdown (`testing/synctest`) | `TestWatcherRunDeterministicSynctest` | `PASS` |
| Owner failure recovery when status unchanged (`failed_settle_head`, `failed_land_commit`) | `TestWatcherAsyncNonBlockingRetryAndOwnerRecovery` | `PASS` |
| Logical session naming (`owner`, `implement`, `verify`, `tiebreak`) + no `--last`/`--continue` | `internal/session/session_test.go` `TestLogicalNamesAndProviderFlags` | `PASS` |
| One active invocation per session across restarts + manual takeover `Clear` guard | `TestRegistryOneActiveInvocationAndTakeover` | `PASS` |
| Wake for A claims B (`KV-12`) binds returned worktree/epoch + `KVASIR_CONTEXT_DIR` | `TestWakeForAClaimsBAndOwnerNeverClaimsAndReleaseOnFailure` | `PASS` |
| Busy session releases claim immediately instead of queuing | `TestWakeForAClaimsBAndOwnerNeverClaimsAndReleaseOnFailure` | `PASS` |
| Owner wake never calls `claim` | `TestWakeForAClaimsBAndOwnerNeverClaimsAndReleaseOnFailure` | `PASS` |
| Lost provider session rebuilds once + review prompt omits rationale | `TestLostSessionRebuildAndReviewPromptNoRationale` | `PASS` |
| Missing/stale brief caught before work; atomic revisions preserved; stale reports rejected; rationale excluded from `ReviewPromptContext`; traversal rejected | `internal/brief/context_test.go` `TestBriefRevisionsAndCheckBeforeWork`, `TestBriefReportMatchingAndReviewIsolation` | `PASS` |
| Shared context survives `kvasir doctor` and `kvasir prune` untouched | `cmd/kvasir/cli_test.go` `TestCLIContextSurvivesDoctorAndPrune` | `PASS` |
| Stale epoch cannot deliver after reassignment | `internal/bus/bus_test.go` (existing Step 3 fencing tests) | `PASS` |

## 4. Untested / Open Live Gate Items (Explicit Disclosure)

- **Live 3-CLI disposable Git fixture (`TODO.md` §3.5 C bullet 4) — NOT YET RUN (gate remains OPEN):**
  - `codex` (`0.179.0`), `claude` (`2.1.353`), and `agy` (`1.6.1`) were version- and `--help`-probed only. No live LLM turns were executed in this pass to avoid spending quota/subscription usage without explicit operator invocation.
  - Standalone `gemini` CLI is **not installed** on this host (`agy` is used as the default binary for `BuiltinProvider("gemini", "")`).
  - Before closing the live gate, run a disposable Git fixture with `kvasir watch --interval 2s` and `wake_cmd = ["kvasir", "wake-worker"]` (with a worker lacking ticket access), exercising reject-with-reproducer → rework → reverify → settle → land locally → `kvasir doctor`, and record CLI versions, commands, results, manual interventions, wake failures, elapsed time, and available usage alongside `.kvasir/events.jsonl`.
- **Minor residual test gaps for cross-family reviewers to scrutinize:**
  - Dedicated end-to-end test invoking `kvasir watch --once` against a real shell script subprocess (process-group kill on timeout in `internal/watch/proc_unix.go`).
  - Dedicated test exercising `WorkerAdapter.handleReadyWake` when `bus.Claim` succeeds and `runner.Run` fails (verifying `Release` is called with the bound epoch).
  - Dedicated test asserting zero `Renew` calls during a hung provider invocation in `WorkerAdapter`.
