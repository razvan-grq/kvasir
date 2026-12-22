# Kvasir workspace rules

These rules apply to every model family working in this repository.

## Boundaries

- Never read or write another family's private directory, such as `.claude/`, `.gemini/` or `.codex/` (`KV-02`). Share state only through repository files and `.kvasir/`.
- Change [the protocol](spec/PROTOCOL-V2.md) only when the owner asks for it.
- Kvasir supports macOS and Linux. Build with `CGO_ENABLED=0`.
- Runtime dependencies are the Go standard library and one TOML parser.

## Changes

- Keep changes small: one purpose per commit and at most about 400 changed production lines. Deletions and moves can be larger.
- Pass the struct when a function needs two or more of its fields.
- Add a helper only when it has a second caller or its name explains something.
- Add a test case to an existing table before writing a new test. Name tests after behavior, not after a review or ticket.
- Reviewers report findings. They do not commit tests.
- Use [Conventional Commits](https://www.conventionalcommits.org/en/v1.0.0/). `scripts/commit-msg` checks them.

## Checks

```sh
go vet ./cmd/... ./internal/...
go tool -modfile=tools/go.mod golangci-lint run ./cmd/... ./internal/...
go test -tags nosync ./cmd/... ./internal/...
CGO_ENABLED=0 go build ./cmd/kvasir
```

While editing, add `-short` to the test command. It skips the slow tests that use Git, build binaries or wait for processes. Run the full command before handing off, since a pass with `-short` says nothing about the skipped tests. The `nosync` tag skips disk flushes and is only for tests. After editing `spec/tla/` or a state transition in `internal/bus/`, also run `bash spec/tla/verify.sh --quick`, and the full script before a milestone. See [verify-kvasir-protocol](.agents/skills/verify-kvasir-protocol/SKILL.md). For Go code, see [go-kvasir](.agents/skills/go-kvasir/SKILL.md).

## Working in existing code

Owners inspect the module before assigning files. Include this paragraph in an assignment when the worker cannot see this file. Give reviewers the same criteria without the implementer's reasons.

> Before editing, trace the behavior and compare nearby implementations and tests. Follow local guidance, names, boundaries, error handling and fixture conventions. Reuse helpers and parameterize shared cases where clear. Verify any delegated research yourself. Cite the examples behind your choices, explain material departures and check portability in a clean checkout. For independent review, examine the baseline, diff and tests before reading implementation rationale.

## After landing

Record the target branch and commit. Save evidence outside disposable worktrees before cleaning up. Remove only worktrees created for this task whose work is preserved and whose processes have stopped. Use `git worktree remove` without force, and keep anything uncertain.

If `notes/CHANGE-CARDS.md` exists, add a [change card](.agents/skills/change-card/SKILL.md) after a substantial change.
