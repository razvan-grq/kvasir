---
name: go-kvasir
description: >-
  Write, refactor, benchmark, and lint pure-Go (CGO_ENABLED=0, Go 1.27+) code for
  Kvasir with strict domain package splits, zero-IO internal/model, consumer-owned
  ports, zero-allocation string/path hot paths, cyclomatic complexity <= 13,
  golangci-lint v2, and spec/PROTOCOL-V2.md 0.1.2 alignment.
license: MIT
metadata:
  synthesized_from:
    - spf13/go-skills go/SKILL.md (MIT) — 7-rung necessity ladder, flat domain packages, consumer-discovered interfaces, os.Root confinement
    - cxuu/golang-skills (Apache-2.0) — flat guard-clause control flow, package naming, strconv/Builder zero-alloc patterns
    - wondelai/skills software-design-philosophy (MIT) — Ousterhout deep modules & defining errors out of existence
    - samber/cc-skills-golang golang-lint (MIT) — golangci-lint v2 formatters & nolintlint discipline
    - JetBrains/go-modern-guidelines FEATURES.md (Apache-2.0) — Go 1.27 stdlib idioms (see references/modern-go-features.md)
---

# Go 1.27+ (`CGO_ENABLED=0`) Engineering for Kvasir

Load this skill alongside `poka-yoke`, `better-cli`, and `go-property-and-trace-testing` before creating or editing any `.go` file, `go.mod`, or `.golangci.yml` in Kvasir.

## 1. Domain Package Map & Acyclic Import DAG (DDD Without Shallow Layers)

Keep packages **flat (one level under `internal/`), deep (narrow exported API hiding hard state/lock details), and named by domain**—never create `util`, `common`, `helpers`, `service`, `repository`, or anemic pass-through DTO layers:

```text
internal/model      (ZERO IO: pure aggregates, value objects, KV-09 lattice, KV-07 integer gate, KV-10 lexical scopes)
      ▲
internal/bus        (Protocol 0.1.2 state transitions; defines consumer-owned ports: Clock, LockStore, GitRepo, Runner)
      ▲
internal/worktree   (Git worktree/ref/diff adapter implementing GitRepo)
internal/watch      (Zero-LLM daemon, lease sweep & staggered wake_cmd scheduler)
      ▲
cmd/kvasir          (Explicit constructor wiring, flag parsing, human/JSON formatting, exit codes)
```

- **Enforce the DAG structurally** via a `go list -f '{{.ImportPath}} -> {{.Imports}}' ./...` test in `internal/model`: `internal/model` MUST NOT import `os`, `os/exec`, `io`, `net`, `syscall`, `golang.org/x/sys`, `time` (except pure `time.Duration` if ever needed; bus timestamps are `int64` ns), or any TOML package.
- **Consumer-owned narrow interfaces (`1–4` methods):** Define interfaces in `internal/bus` (where consumed), accept interfaces, return concrete structs, and copy slices/maps defensively across package boundaries (`write_scope`, `tried_families`, `findings`).

## 2. Necessity Ladder, Minimal Deps & Live `go doc`

Before adding a helper, type, or dependency, walk the 7-rung necessity ladder (`spf13`):
1. Does it need to exist at all? -> 2. Is it already in **Go `1.27` stdlib**? -> 3. Can the Go toolchain solve it? -> 4. Does our existing module graph cover it? -> 5. Is 5–15 lines of stdlib clearer? -> 6. Smallest zero-CGO dependency (`AGENTS.md` §5 cap) -> 7. Explicit justification.

- **Allowed runtime dependencies (`AGENTS.md` §5):** Go `1.27` stdlib + **1** pure-Go MIT TOML parser (`github.com/pelletier/go-toml/v2` or `github.com/BurntSushi/toml`) + `golang.org/x/sys` (`unix.Flock` / `windows.LockFileEx`). Stdlib `flag` + subcommand dispatch in `cmd/kvasir` (no Cobra/Viper/DI frameworks; no `pgregory.net/rapid`).
- **Verify APIs live before coding:** Run `go doc <pkg>.<Symbol>` (or `gopls` MCP `go_package_api` if configured) rather than guessing signatures. Keep `go 1.27` in root `go.mod` (`go test` vets `stdversion` automatically).
- **Isolate dev tools from root `go.mod`:** Pin `golangci-lint` v2 and `govulncheck` in a separate `tools/go.mod` (`go tool -modfile=tools/go.mod ...`) or release binary so linter dependencies never pollute root `go.mod` / `go.sum`.

## 3. Verified Go `1.27` Stdlib Checklist (See `references/modern-go-features.md`)

- **`encoding/json/v2` & `encoding/json/jsontext`:** Prefer for `.kvasir/*.json`, `events.jsonl`, and `--json` CLI output. By default `json/v2` encodes `nil` slices as `[]` and `nil` maps as `{}` (Poka-Yoke for non-nullable `PROTOCOL-V2.md` §3/§7 collections like `exclude_families`, `tried_families`, `findings`, `touched_*`, `family_wip`, `gates`), supports `omitzero`, `RejectUnknownMembers`, and `Deterministic` map key ordering. Pin wire shapes with golden tests.
- **`*os.Root` (`os.OpenRoot(".kvasir")`):** Confine all `.kvasir/` file reads, temp-file writes, `fsync`, atomic `Rename`, `MkdirAll`, and `dlq/` moves through `*os.Root` to make symlink/traversal escapes unrepresentable. **Note:** `os.Root` is confinement, not lexical sanitization—`KV-10` lexical path validation (`/`, `.`, `..`, wildcards, Windows reserved device names) still runs in `internal/model`.
- **`testing/synctest`:** Use `synctest.Test` and `synctest.Wait` for deterministic, zero-sleep virtual-clock tests of `internal/watch` and concurrent lease timers.
- **Modern stdlib helpers:** `strings.SplitSeq` / `Lines` / `FieldsSeq`, `strings.Cut` / `CutPrefix` / `CutSuffix` / `CutLast` (`Go 1.27`), `bytes.CutLast`, `slices`, `maps`, `cmp.Or`, `errors.Join`, `t.Context()`, and `b.Loop()`.

## 4. Performant String & Path Manipulation (`0 allocs/op` Hot Paths)

- **`KV-10` path validation & case-folded overlap (`internal/model`):**
  - Iterate path segments with `strings.SplitSeq(p, "/")` and split suffixes with `strings.Cut` / `strings.CutPrefix` / `strings.CutSuffix` / `strings.CutLast` (**`0` heap allocations**—never `strings.Split` or `filepath.Clean` on repo-relative slash paths).
  - Compare case-folded segments/prefixes/suffixes with `strings.EqualFold` (**`0` allocations**—never allocate copies via `strings.ToLower`).
  - Enforce **`0 allocs/op`** in unit tests via `testing.AllocsPerRun(100, func() { ... })` AND benchmark with `go test -bench=. -benchmem`.
- **Formatting & `events.jsonl` serialization:**
  - Use `strconv.AppendInt` / `strconv.AppendUint` / `strconv.AppendQuote` or `encoding/json/v2` (`MarshalWrite` / reusable `jsontext.Encoder`) and `strings.Builder` with `Grow(n)` instead of `fmt.Sprintf` on hot paths.
  - Pre-size slices (`make([]T, 0, n)`) and maps (`make(map[K]V, n)`) whenever capacity `n` is known.

## 5. Readability, Cyclomatic Complexity `<= 13` & `.golangci.yml` v2

- **Happy path left-aligned:** Return early on guard failures; avoid `else` after `return`/`continue`; extract named domain predicate helpers (`canSettle`, `reviewGateSatisfied`, `isEligibleFamily`) so every function stays small, linear, and **cyclomatic complexity `<= 13`**.
- **Protocol `0.1.2` lock discipline (`KV-03`, `KV-19`, `TR-22`):** Acquire locks strictly in order `merge.lock` → `bus.lock` (encapsulate lock ordering in one `internal/bus` helper so reverse acquisition cannot be called). Both `settle` and `land` acquire `merge.lock` **first** (never run a fail-fast guard check before `merge.lock` or reuse any pre-`merge.lock` read), then under `bus.lock` verify guards and snapshot `(E_0, B_0, H_0)` or `(I, T)` (releasing both locks and refusing on mismatch), release `bus.lock` while running git merge / `integration_cmd` / `holdout_cmd` under `merge.lock`, and re-acquire `bus.lock` for the commit re-check and `pending_head` CAS update.
- **`golangci-lint` v2 (`version: "2"`):**
  - `linters`: `govet`, `staticcheck`, `errcheck`, `errorlint`, `gocyclo` (`min-complexity: 13`, tests exempt), `revive`, `gocritic`, `perfsprint`, `prealloc`, `nolintlint` (`require-specific: true`, `require-explanation: true`—every `//nolint:<linter> // <reason>` must justify itself).
  - `formatters`: `gofumpt`.

## 6. Dual Agent/Human CLI Contract (`cmd/kvasir` + `better-cli`)

- `stdout` emits pure machine-parseable JSON (`--json`, or deterministic human table/summary when `--json` is off); all warnings/diagnostics go to `stderr`. Never prompt interactively.
- **Semantic exit codes (`better-cli`):** `0` success · `1` unexpected runtime/IO failure · `2` CLI flag/usage error · `3` stimulus/handoff not found · `4` actor permission refusal (`KV-01`, `KV-08`, `KV-16`) · `5` protocol state/guard/epoch-fence refusal (`KV-07`..`KV-20`, zero state/seq mutation except committed pre-`claim` `KV-12` `expire`s) · `75` transient lock contention · `78` invalid `kvasir.toml` / `holdouts.toml` (`KV-06`).
- **`merge.lock` wait policy (§13.5):** `settle` and `land` wait on `merge.lock` up to a bounded duration (default `--lock-wait=30s`), emit a progress message to `stderr` while waiting, and exit `75` on timeout before any guard check or state read so agents can retry cleanly without hitting shell timeouts.
- **Human-only external verbs (`resume` under `KV-08`, CLI `reset` under `KV-16`):** Refuse unless caller passes an explicit human actor flag (`--actor=human` / `--human`); keep any TTY check behind an injectable CLI IO/env struct on `cmd/kvasir` (never raw `os.Stdin` inside `internal/bus`) so `go test` CLI integration harnesses remain 100% non-interactive and deterministic.

## 7. Pre-Handoff Verification Gate

```bash
go tool -modfile=tools/go.mod golangci-lint run
go test -race ./...
go test -bench=. -benchmem ./internal/...
go tool -modfile=tools/go.mod govulncheck ./...
bash spec/tla/verify.sh --quick   # mandatory whenever internal/bus transitions or guards change
```
