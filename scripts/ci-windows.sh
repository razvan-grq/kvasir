#!/usr/bin/env bash
# From the repository root in Git Bash on Windows with Go 1.27.5 and Git:
# bash scripts/ci-windows.sh
set -euo pipefail
export GOTOOLCHAIN=go1.27.5 GOWORK=off CGO_ENABLED=0
out=$(mktemp -d)
trap 'rm -rf -- "$out"' EXIT

git --version
go build ./cmd/... ./internal/...
go build -o "$out/kvasir.exe" ./cmd/kvasir
"$out/kvasir.exe" version
TMP="$out" TEMP="$out" TMPDIR="$out" "$out/kvasir.exe" demo

# internal/session/regressions_test.go uses syscall.Kill even at compile time.
go test -count=1 ./internal/model ./internal/bus ./internal/brief
# These three notifier fixtures execute /bin/sh scripts.
go test -count=1 ./internal/watch -skip '^TestGR83(2LongStderrExecNotifierBudgetsAndMarkers|2LongStderrWrongExitAndTrailingNoiseRetry|ExecNotifierJSONEnvelopeParsing)$'
# The holdout fixture puts raw backslashes in TOML. The merge runner invokes POSIX test.
go test -count=1 ./internal/worktree -skip '^Test(HoldoutFileProvider|GitAdapterDiffRenameAndMerge)$'

# Exclude specific fixtures so new cmd tests run by default. Linux runs all.
# POSIX integration commands (true, test, sh and cmp).
skip='BinaryDelivery|CLIEndToEndLifecycleAndDoctor|GR81CLISafeLandEndToEnd|PruneDirtyTerminal|PruneLaunchEvidence|RedIntegrationOutput|ReworkOnPinnedIntegration|FirstClaimExample'
# Shell launcher scripts and a shell wrapper for Git.
skip+='|GR811CLISecondInspectionRefusal|GR78AndGR80CLIIncompleteAndCompletedTurn|GR78CLICompletedDeliverReturnsZero|GR78CLIWatchBoundaryOwnerRetryAndWorkerIncomplete'
skip+='|GR83CLIAndWatchBoundaryIncompleteAndResolved|WakeWorkerPassesFamilyTierToProvider|OfflineSetup'
skip+='|StatusAndWakeMissingLauncherBlocker|StatusAndWakeIncompleteOwnerDecisionBlocker|StatusSuccessfulVerifiedLandingAndDiffInspection|StatusDistinguishesRunningWaitingBlockedAndUnknown|StatusRemembersLaunchFailure'
# These build an extensionless executable. DemoIsolation also sends os.Interrupt.
skip+='|DemoIsolation|StatusIsStrictlyReadOnlyAndPreservesJSONContract'
# Go on Windows checks TMP before TEMP. The demo directory test overrides TEMP.
unset TMP
# GR-56: Windows kills only the wrapper. Keep the clean-exit and success cases.
go test -count=1 ./cmd/... -skip "^Test(${skip})$|^TestT1InterruptionBeforeDelivery$/^watch_timeout_sigkill$"
