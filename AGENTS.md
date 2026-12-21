# Kvasir — Workspace Agent Rules (`AGENTS.md`)

Shared, vendor-neutral operating rules for every AI model family working in this repository.

## 1. Boundaries & Frozen Files
- **Vendor isolation (`KV-02`):** Never read or write another family's private directory (`.claude/`, `.gemini/`, `.codex/`, etc.). Shared state lives only in repository files (and `.kvasir/` once initialized).
- **Frozen protocol & Step 1 review:** `spec/PROTOCOL-V2.md` (`0.1.2`, `Status: Frozen`) and `notes/SPEC-REVIEW.md` are frozen. Do not edit `spec/PROTOCOL-V2.md` without an explicit owner decision.
- **Append-only review ledgers:** Active cross-family reviews (such as `notes/TLA-REVIEW.md`) are strictly append-only; never edit an earlier numbered section.

## 2. Two-Phase `settle`/`land` & `KV-18` Semantics in `0.1.2` (`TR-03`, `TR-04`, `TR-16`, `TR-18`, `TR-22`)
- `spec/PROTOCOL-V2.md` `0.1.2` incorporates all Step 2 TLC concurrency fixes and carried wording clarifications (`docs/TLA-REPORT.md` §1, `spec/tla/mutations/Mut15..20.cfg`):
  1. Both `settle` and `land` (`KV-19`) MUST acquire `merge.lock` **first**, then under `bus.lock` verify guards and record snapshots (`E_0 = h.claim_epoch`, `B_0 = h.child_budget`, `H_0 = head(kvasir/<stm>/integration)` for `settle`; `I = head(kvasir/<stm>/integration)`, `T = head(bus.target_branch)` for `land`; releasing both locks and refusing on failure), release `bus.lock` across the worktree merge and `integration_cmd`/`holdout_cmd` run, and re-acquire `bus.lock` to re-check `E_0`, `B_0`, `H_0` / `T`, mode, status, and active handoffs/reviews before persisting `pending_head`. Do NOT run a fail-fast guard check before acquiring `merge.lock` (nor reuse any pre-`merge.lock` read): callers queue on `merge.lock` first so a call waiting behind an in-flight merge sees post-commit state.
  2. In `KV-18`, the `settled` `tiebreak` governs (falling back to the `settled` `verify` if a `tiebreak` terminated in `dlq`), and when `requires_verify == false`, settled optional reviews do not gate `settle`.

## 3. Protocol & State-Machine Verification
- Whenever editing `spec/tla/` or `internal/bus/` state transitions, follow `.agents/skills/verify-kvasir-protocol/SKILL.md` and run `bash spec/tla/verify.sh --quick` during iteration and full `bash spec/tla/verify.sh` before milestone handoff.

## 4. Voice-Addressable Change Cards (`notes/CHANGE-CARDS.md`, local-only via `.gitignore`)
- **Before substantive edits:** If `notes/CHANGE-CARDS.md` exists locally, skim the latest 1–2 entries so you do not silently undo an active shortcut or judgment call.
- **After substantive edits** (changes to `spec/`, `internal/`, `cmd/`, `.agents/skills/`, verification suites, or multi-file project setup — skipping Q&A, trivial fixes, and formal review turns in `notes/*-REVIEW.md`): read `.agents/skills/change-card/SKILL.md`, append a ~15-line `CC-<nn>` card (`W`, `S`, `J`, `B`, `P` spoken handles + `Worth poking at:`) to local `notes/CHANGE-CARDS.md`, and surface the new card ID and key handles briefly at the end of your reply.
- `notes/CHANGE-CARDS.md` is a **local-only, operator-facing, unreviewed** orientation log—do not treat it as a formal cross-family review queue.

## 5. Step 3+ Go Engineering, Complexity, Tooling & Git Standards
- **DDD package splits & deep modules (`CGO_ENABLED=0`, `go1.27+`):** Keep `internal/model` zero-IO (pure domain aggregates, value objects, evidence lattice, leaky gate, `KV-10` scopes); define narrow consumer-owned port interfaces in `internal/bus`; isolate OS/filesystem, git worktree, TOML, and daemon adapters in outer packages (`internal/worktree`, `internal/watch`, `cmd/kvasir`) with strictly acyclic inward dependencies and fast static builds.
- **Modern Go features, live `go doc` & minimal dependencies:** Check `go doc` on stdlib and third-party packages before writing helpers. Leverage `go1.27` stdlib directly (`*os.Root` confinement, `testing/synctest`, `strings.SplitSeq`/`Lines`/`Cut*`/`EqualFold`, `slices`, `maps`, `cmp`, `iter`, `unique`, `omitzero`, `t.Context()`, `testing.B.Loop()`, `go.mod` `tool` directives). Keep runtime dependencies minimal (stdlib + 1 vetted pure-Go TOML parser + `golang.org/x/sys` for `Flock`/`LockFileEx`).
- **Performant string & path manipulation:** Use zero-allocation `strings.Cut*`, `strings.SplitSeq`/`Lines`, and `strings.EqualFold` (no `strings.ToLower` copy allocs or `strings.Split` slice allocs on `KV-10` path validation/overlap), pre-sized `strings.Builder` (`Grow`), and `strconv.Append*`; benchmark hot scope, gate, and `events.jsonl` paths with `go test -bench=. -benchmem`.
- **Readability, cyclomatic complexity `<= 10` & Go tooling:** Prefer flat guard-clause control flow (happy path left-aligned) and enforce **cyclomatic complexity `<= 10` per function** structurally via `.golangci.yml` (`golangci-lint` v2: `gocyclo <= 10`, `gofumpt`, `govet`, `staticcheck`, `errcheck`, `errorlint`, `revive`, `gocritic`, `perfsprint`, `prealloc`), `govulncheck ./...`, and `go test -race ./...`.
- **Git baseline & Conventional Commits:** Commit #1 checks in the `.gitignore`-filtered baseline (`spec/`, `docs/`, `scripts/`, `.agents/skills/`, `AGENTS.md`, `README.md`, `TODO.md`, and `.gitignore`, keeping `/notes/` and `/CLAUDE.md` local-only); **every commit after Commit #1** MUST follow **Conventional Commits 1.0.0** (`<type>(<scope>): <imperative summary>`, enforced by `scripts/commit-msg`).

## 6. Working in an existing codebase

All model families use [repository-familiarization](.agents/skills/repository-familiarization/SKILL.md) before assigning files, implementing, reworking or independently reviewing changes. Open the linked file directly if the client does not discover skills. Owners inspect the target module before prescribing filenames or scopes.

When a worker cannot access this skill in its checkout, include the following in the assignment. Give reviewers the same criteria without the implementer's rationale.

> Before editing, trace the behavior and compare nearby implementations and tests. Follow local guidance, names, boundaries, error handling and fixture conventions. Reuse helpers and parameterize shared cases where clear. Verify any delegated research yourself. Cite the examples behind your choices, explain material departures and check portability in a clean checkout. For independent review, examine the baseline, diff and tests before reading implementation rationale.

## 7. After local landing

The supervisor records the actual target branch and commit, captures and validates measurements, and saves evidence outside disposable worktrees before cleanup. For an authorized cleanup, inventory linked worktrees and remove only those created for this task whose work is preserved and whose processes have stopped. Inspect staged, unstaged, untracked and ignored files. Keep the primary checkout, live or shared trees, unique work and uncertain paths. Use ordinary `git worktree remove` without force. Preserve refs and run records. Report removed and retained paths, reasons and cleanup time separately.
