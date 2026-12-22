---
name: go-kvasir
description: >-
  Write or change Go code in Kvasir. Covers the package layout, lock order,
  exit codes and the checks to run.
license: MIT
---

# Go in Kvasir

## Packages

```text
internal/model      pure domain types and rules, no IO
internal/platform   file locks, disk syncs, process groups
internal/bus        protocol state changes, defines the ports it needs
internal/worktree   git, kvasir.toml, command runner
internal/brief      context files shared with workers
internal/execution  attempt and check records
internal/session    provider CLIs and session registry
internal/watch      wake loop
cmd/kvasir          flags, output, exit codes
```

`internal/model` has no IO. `internal/bus` imports only `model` and `platform`. Tests in `internal/model/arch_test.go` enforce both.

## Style

- Pass the struct when a function needs two or more of its fields. Pass the value when it needs one.
- Do not unpack a struct only to forward it.
- Keep a helper with one caller only when its name explains something.
- Return early. The linter limits complexity to 13 in production code.
- Use the standard library first. The only runtime dependency is one TOML parser.

## Rules that protect data

- Take `merge.lock` before `bus.lock`, never the reverse. `settle` and `land` take `merge.lock` before they read any state, release `bus.lock` while git and the checks run, then check the state again before committing (`KV-03`, `KV-19`).
- Open `.kvasir/` through `*os.Root`. Write to a temporary file, `platform.Sync`, rename, then `platform.SyncDir`.
- Only a human can `resume` or `reset`.

## CLI

Standard output carries the result, standard error everything else. Never prompt.

Exit codes: `0` success, `1` unexpected failure, `2` usage, `3` not found, `4` actor not allowed, `5` refused by protocol state, `75` lock busy, `78` invalid configuration.

## Tests

Put a test in the file named after the behavior and add a table case before adding a function. Name it after what breaks, not after a review or ticket. The shared Git and build helpers skip under `-short`. A slow test that uses neither checks `testing.Short()` itself.

```sh
go vet ./cmd/... ./internal/...
go tool -modfile=tools/go.mod golangci-lint run ./cmd/... ./internal/...
go test -short -tags nosync ./cmd/... ./internal/...   # while editing
go test -tags nosync ./cmd/... ./internal/...          # before handing off
bash spec/tla/verify.sh --quick   # when internal/bus transitions or guards change
```
