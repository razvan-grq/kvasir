# Step 3.5 (A–C) Verification Evidence & Cross-Family Review Handoff

> **Historical record.** It records checks on the Step 3.5 candidate in December 2026. Paths under `notes/` are local evidence that is not in the repository. It is not updated as the code changes. See the [roadmap](../TODO.md) for open items and the [documentation index](README.md) for current documents.

> **Current test names.** In [the session regression suite](../internal/session/regressions_test.go), GR-45 is now covered by `TestWorkerEnvIncludesPrimaryRepoAndContext` and GR-59 by `TestPreflightPreventsClaimAndReleasesUnstartableSwitch`. The table below retains the original names.

> Scope: `TODO.md` Step 3.5 **Sections A–C** only. **Section D** (`GR-24`, `GR-42`..`GR-44`, `GR-35`, `GR-31`) remains separate and untouched. **Step 4** has not started. `spec/PROTOCOL-V2.md` (`0.1.2`, frozen) and `events.jsonl` wire schema are unchanged.

## 1. Installed Provider CLIs (Read-Only Probe)

| Family | Binary Found | Version | Verified Headless Session Flags |
|---|---|---|---|
| `codex` | `~/.local/bin/codex` | `codex-cli 0.179.0` | `exec --json <prompt>` / `exec resume --json <session_id> <prompt>` (never `--last`) |
| `claude` | `~/.local/bin/claude` | `2.1.353 (Claude Code)` | `--print --output-format json --session-id <uuid> <prompt>` / `--resume <session_id>` (never `--continue`) |
| `gemini` | `~/.local/bin/agy` *(standalone `gemini` not installed)* | `1.6.1` | `--output-format json --add-dir <wt> --print=<prompt>` / `--output-format json --add-dir <wt> --conversation <id> --print=<prompt>` (never `--continue`; `--print` takes the prompt as its value, `GR-75`) |

> **Provider session scoping (`GR-77`):** Claude Code (`2.1.353`) scopes sessions to the working directory (`cwd`). Because each rework claim uses a new worktree path (`…__e<epoch>`), `claude --resume <id>` there fails with `No conversation found with session ID: <id>` and the adapter rebuilds a fresh session. Implementer session continuity across rework does not hold for Claude.

## 2. Automated Verification Commands & Results (Revised Candidate)

- `go tool -modfile=tools/go.mod golangci-lint run ./...` → **`0 issues.`**
- `go tool -modfile=tools/go.mod govulncheck ./...` → **`No vulnerabilities found.`** (`go1.27.5 darwin/arm64`)
- `CGO_ENABLED=0 go build ./... && GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./...` → **`exit 0`**
- `CGO_ENABLED=0 go test -race -cover ./...` →
  - `cmd/kvasir`: `54.5%`
  - `internal/brief`: `72.3%`
  - `internal/bus`: `69.7%`
  - `internal/model`: `75.0%`
  - `internal/session`: `75.9%`
  - `internal/watch`: `82.4%`
  - `internal/worktree`: `68.6%`
- `CGO_ENABLED=0 go test -count=50 -run TestConcurrentSourceAndBriefPublishKeepsAllRevisions ./internal/brief` → **`PASS` (`50/50`)**
- `sh notes/step35/check-cli.sh` *(local preserved CLI fixture)* → **`exit 0`** (undelegated `match-report` rejected with `REPORT_UNACCEPTED`; worker in changed worktree receives primary `KVASIR_REPO` and executes `kvasir renew` cleanly)

## 3. Permanent Regression Coverage Matrix (GR-45..GR-63)

| Finding | Scenario Proven | Test Location | Result |
|---|---|---|---|
| `GR-45` | Primary `KVASIR_REPO` exported on every launch/resume; worker in claim worktree renews primary bus without `--repo` | `internal/session/regressions_test.go` `TestGR45PrimaryRepoExported`, `sh notes/step35/check-cli.sh` | `PASS` |
| `GR-46` | Still-ready hint A wakes after claimed peer B settles (without restart or hot loop) | `internal/watch/regressions_test.go` `TestReconcileStillReadyAfterClaimedPeerSettles` | `PASS` |
| `GR-47` | Historical `FailedLandCommit`/`FailedSettleHead` stop hiding new actionable `TestedCommit` | `internal/watch/regressions_test.go` `TestReconcileLandAndSettleAfterHeadAdvances` | `PASS` |
| `GR-48` | `context match-report` rejects undelegated/unaccepted/superseded tuples against live bus (`REPORT_UNACCEPTED`), permits prior settled rejection with `--allow-prior-rejection` | `internal/brief/regressions_test.go` `TestVerifyReportAgainstBus`, `sh notes/step35/check-cli.sh` | `PASS` |
| `GR-49` | Ordinary non-zero exit keeps stored `ProviderSessionID` and does NOT replay; explicit session-loss re-verifies ownership/epoch/brief before rebuilding | `internal/session/regressions_test.go` `TestOrdinaryFailureDoesNotDiscardSessionOrReplay`, `internal/session/session_test.go` `TestLostSessionRebuildAndReviewPromptNoRationale` | `PASS` |
| `GR-50` | Invocation token rejects stale `Release` (`ErrStaleInvocation`); surviving `ChildPID` blocks `Clear` and `Acquire` even after adapter exits | `internal/session/regressions_test.go` `TestInvocationTokenAndLiveChildBlockTakeover` | `PASS` |
| `GR-51` | Cross-process `capacity.json` slot reservation prevents concurrent adapters from over-claiming (`ErrCapacityFull`, 0 extra claims) | `internal/session/regressions_test.go` `TestCrossProcessCapacitySharedAcrossAdapters` | `PASS` |
| `GR-52` | Exact collision-free `Key` separates `H-1` and `H_1` | `internal/session/regressions_test.go` `TestSessionKeyDoesNotCollapsePunctuation` | `PASS` |
| `GR-53` | 16 concurrent `PublishSource` calls produce 16 unique archived revisions under cross-process `.lock` + `syncDir` | `internal/brief/regressions_test.go` `TestConcurrentSourceAndBriefPublishKeepsAllRevisions` | `PASS` |
| `GR-54` | `CheckBriefForAssignment` rejects swapped IDs, wrong rounds, and wrong `Kind` | `internal/brief/regressions_test.go` `TestBriefCheckRejectsSwappedIdentityAndKind` | `PASS` |
| `GR-55` | Identical report retry is idempotent; conflicting overwrite returns `ErrReportConflict` | `internal/brief/regressions_test.go` `TestReportImmutableRetryAndConflict` | `PASS` |
| `GR-56` | Windows direct-child-only kill warning logged on `watch` startup (documented in `docs/PROTOCOL-NOTES.md`; no runtime Windows test on macOS host) | Static inspection of `internal/watch/proc_windows.go` + `GOOS=windows` build | `WARN/DOC` |
| `GR-57` | Actionable exit codes/markers preserved across subprocess boundary (`SESSION_BUSY`/`CAPACITY_FULL` -> exit 75, `MISSING_CLI` -> 78, `CONTEXT_MISSING` -> 5, `AUTH_FAILURE` -> 4); human `session list` prints `active_pid`/`child_pid` | `cmd/kvasir/session_context.go` `failSessionErr`, `sessionList`; `internal/watch/watcher.go` `classifyWakeError` | `PASS (unit/code)` |
| `GR-58` | Scoped headless setup, fresh/resume preflight and autonomous three-provider cycle | `docs/WORKER-PLAYBOOK.md` §5 and LF-004 below | `PASS (tested macOS setup)` |
| `GR-59` | Known setup failures (missing CLI / missing hinted brief / full slot) preflighted BEFORE `claim`; genuinely unstartable `KV-12` switched claim releases with logged error; post-start non-zero exit preserves claim | `internal/session/regressions_test.go` `TestGR59PreflightPreventsClaimAndReleasesUnstartableSwitch`, `TestOrdinaryFailureDoesNotDiscardSessionOrReplay` | `PASS` |
| `GR-60` | Busy owner wakes stay pending indefinitely without consuming retry budget | `internal/watch/regressions_test.go` `TestBusyOwnerWakeRemainsPendingWithoutExhaustion` | `PASS` |
| `GR-61` | Alerts bypass saturated worker slots; `WakeTimeout` documented independently of lease renewal | `internal/watch/regressions_test.go` `TestAlertsBypassSaturatedWorkerSlots` | `PASS` |
| `GR-62` | Dead `lastHaltSeq` removed, volatile rank omitted from ready key, historical reviews of settled parents skipped, obsolete state keys pruned | `internal/watch/regressions_test.go` `TestHistoricalSettledReviewSkipped` | `PASS` |
| `GR-63` | Real `ExecNotifier` timeout kills hung shell script promptly (Unix) | `internal/watch/regressions_test.go` `TestRealExecNotifierTimeoutKillsSubprocess` | `PASS` |

## 4. Live fixture result and remaining coverage gaps

- **LF-004 · PASS · Step 3.5 C and GR-58 closed on 2026-12-20.** On macOS arm64, `4b6783aefa35c305f2ef0755fac4a2ce8cfc43b1` ran Codex 0.179.0, Claude Code 2.1.353 and agy 1.6.1 with scoped launchers. All three passed fresh/resume preflight. Codex delivered a deliberately partial patch. Claude rejected it with a failing test, Codex repaired it and a fresh Claude session approved. Gemini settled and landed `b2dde2c` in the disposable repository 711.2 s after delegation. Clean landed tests and `doctor` passed (17 events). The supervisor reported zero relays or rescues. Evidence is local in `notes/fixtures/LF-004/`.
- **GR-81 and GR-81.1 closed on `abb100a`.** Offline retests confirmed safe refusal when the target branch is checked out, preservation of user changes, and recovery after a failed cleanup write or uncertain ref update. Leave the target free throughout landing as described in the [worker playbook](WORKER-PLAYBOOK.md). Verify the integrated commit before #776.
- **Windows runtime behavior (`GR-56`):**
  - Only `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./...` was verified on this macOS host; Windows descendant cleanup remains unsupported until a Job Object is implemented.
- **Simulated-only coverage still relying on unit fakes (explicitly noted for reverification):**
  - End-to-end multi-process `kvasir watch` + real `kvasir wake-worker` crashing mid-settle/mid-land and exercising full owner recovery against an actual Git repo (watcher-level recovery is tested in `internal/watch/regressions_test.go`; CLI worktree/renew/match-report path is tested in `sh notes/step35/check-cli.sh`).
  - Provider-specific real stderr strings for `IsSessionLost` across live Codex/Claude/Agy versions have not been exercised against live servers.
  - Crash injection between archive write and `current.json` rename in `internal/brief` (parallel publication under `.lock` + `syncDir` is proved by `TestConcurrentSourceAndBriefPublishKeepsAllRevisions`, and archive-max scanning recovers orphaned archive numbers by code inspection, not a fault-injection test).
  - Dedicated test asserting zero `Renew` calls during a hung `ExecNotifier` turn (no renewal loop exists in `internal/watch` or `internal/session`) and end-to-end subprocess tests for every `failSessionErr` exit code (`75`/`78`/`5`/`4` are currently verified at unit/code level).
