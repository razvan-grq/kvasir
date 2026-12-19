# Kvasir — Staged Execution Plan

**Stack decision:** **Go (`CGO_ENABLED=0`)** — single static binary across macOS (`arm64`/`amd64`), Linux (`amd64`/`arm64`), and Windows (`amd64`) built in seconds on one runner; native goroutines/`context` for `watch` daemons; build-tagged cross-platform file locks (`Flock` / `LockFileEx`); `go test -race` + native fuzzing (`testing.F`). Minimal deps (stdlib + at most one pure-Go TOML/YAML parser).

---

## Where the Math Fits (3 Waves — Not All at Once)

- **Wave A — Inside the Spec & TLA+ (Step 1–2):** Structural invariants that shape the schema and state machine (`§4.2` Bernstein scopes, `§4.4` `claim_epoch` + `L_max` lease cap + Dershowitz–Manna root rounds + `L1`/`L2`, `§4.5.3` metastable drain/reset, `§4.7` $\Phi \times \Gamma$ evidence lattice, `§4.10` `events.jsonl` fields).
- **Wave B — Pure Go Packages + Fuzz Tests (Step 3):** Deterministic math with simple sensible defaults (`§4.7` lattice meet/join/decay, `§4.3` leaky integrator + cooldown + nociception disjunct, `§4.5.2` backlog backpressure cap $L_{\max}$, `§3.1` greedy conflict-graph wave coloring).
- **Wave C — Post-Data Empirical Calibration (Phase 2+):** Statistical/adaptive formulas *only after* real `events.jsonl` data exists (`§4.6` Beta/Thompson routing + delta-rule weights, `§4.8` correlated-miss diversity $\rho_{ij}$, `§4.5.1` set-point gain $K$, `§4.5.3` synthetic metastable simulations).

---

## Step 1 — 1-Page Protocol Spec (`spec/PROTOCOL-V2.md`)
- [x] Follow `apache/iceberg` `spec-review` discipline: state valid states & invariants (not procedures), say each rule once, use RFC 2119 deliberately
- [x] Freeze the handoff tuple (`id`, `stm`, `parent_id`, `kind`, `capability`, `write_scope`, `read_scope`, `round`, `max_rounds`, `child_budget`, `claim_epoch`, `lease_cap_s`, `status`, `verdict`, `evidence: (fidelity, permanence)`)
- [x] Freeze the state machine (`ready -> claimed -> delivered -> settled | escalated | dlq`, `claimed -> settled` for reviews, `open` / `land` on `kvasir/<stm>/integration`) + explicit metastable `reset/drain` valve
- [x] Freeze the commit & settlement guards (scope containment, fencing epoch match, evidence floor) + serialized `merge.lock` integration & external holdout checks
- [x] Freeze `events.jsonl` schema (logging `FORMAL-MODEL.md §4.10` & `§5.3` fields from Day 1 with `ts_ns` and `seq`)
- [x] Freeze `kvasir.toml` config format (`families`, `roles` & `capabilities` ranked failover, `risk_paths`, integer `gate`, `limits`) + `<UserConfigDir>/kvasir/holdouts.toml`
- [x] Add the $\mu$ math-object column to [docs/VOCABULARY.md](docs/VOCABULARY.md) (`FORMAL-MODEL.md §4.9` & `§5.1`)

## Step 2 — TLA+ Model-Check of the Lease & Epoch Kernel *(before writing daemon code)*
- [x] Write a compact TLA+ spec of `claim`, `renew` (bounded by `L_max`), `expire`/re-offer, `deliver` (epoch-fenced), `settle`, `escalate`, and `reset`
- [x] Verify safety invariants: single holder, monotonic epochs, stale epoch never commits (`C-13`), at most one completion per handoff, waves satisfy Bernstein's conditions
- [x] Verify liveness under weak fairness: `L1` (no stranded ready handoff) and `L2` (every stimulus ends settled or escalated)
- [x] Verify 4 mandatory failing mutations (`BuilderIO/agent-native` pattern): drop epoch check on deliver, drop epoch increment on claim, remove `expire`, allow unbounded `renew` *(expanded to 20 single-guard failing-mutation controls in `spec/tla/mutations/` against `spec/PROTOCOL-V2.md` `0.1.2`; see `docs/TLA-REPORT.md`)*

## Step 3 — Thin Go CLI (`kvasir`) + `-race` / Fuzz / Lint Suite
- [x] Local `git init` + `sh scripts/install-hooks.sh`: check in Commit #1 preserving the `.gitignore`-filtered baseline (`spec/`, `docs/`, `scripts/`, `.agents/skills/`, `AGENTS.md`, `README.md`, `TODO.md`, and `.gitignore`, keeping `/notes/` and `/CLAUDE.md` local-only); enforce **Conventional Commits 1.0.0** on every subsequent commit
- [x] Initialize Go `1.27+` module (`CGO_ENABLED=0`) with clean DDD/hexagonal splits & Go tooling (`tools/go.mod` + `.golangci.yml` v2 enforcing `gocyclo <= 10`, `nolintlint`, `formatters: [gofumpt]`, `perfsprint`, `prealloc`, `govulncheck`): zero-IO `internal/model` (handoff, $\Phi \times \Gamma$ evidence lattice, leaky gate, `KV-10` scopes), `internal/bus` (consumer ports, `*os.Root` atomic writes, cross-platform locks, fencing, `dlq/`, `events.jsonl`), `internal/worktree` (per-slice git worktrees + scope guard), `internal/watch` (zero-LLM daemon + pluggable family wake hooks)
- [x] Implement core commands (`cmd/kvasir`, dual `--json` agent + human UX) — all 14 `0.1.2` protocol verbs (`open`, `delegate`, `claim`, `renew`, `deliver`, `release`, `fail`, `rework`, `settle`, `land`, `escalate`, `halt`, `resume`, `reset`, with `expire` swept automatically by `claim`/`watch`) plus operational subcommands (`init` for bus dir + `.git/info/exclude` + starter `kvasir.toml`, `watch`, `status`, `doctor`, `prune`)
- [x] Enforce `golangci-lint run` (`gocyclo <= 10`), `go test -race ./...`, `testing/synctest` watcher timer tests, `testing.AllocsPerRun` + `-benchmem` zero-alloc string/path benchmarks, and native Go fuzz/property tests (stdlib `testing.F` + exhaustive lattice checks + seeded `math/rand/v2` DST with built-in ~15-line slice-deletion shrinker; no `rapid`) on the evidence lattice, leaky gate, and fencing transitions *(full multi-family reference oracle `GR-24` parked for post-Step-3 polish)*
- [x] Add trace conformance check (`events.jsonl` validated against the `spec/PROTOCOL-V2.md` `0.1.2` state machine)

## Step 4 — Real-World N=2 Trial *(Go / No-Go Gate)*
- [ ] Run `kvasir init` on a **second, unrelated brownfield repository** (different language, no formal `spec/INDEX.md`)
- [ ] Complete 1 real feature/fix cycle across 2–3 model families without manual watcher copy-paste
- [ ] Inspect `events.jsonl`: rounds-to-convergence, babysitting tax, bootstrap time (`< 2 min` target), confirmed catches

## Phase 2 — Remote Release, Identity & Adaptive Math *(only after Step 4 succeeds)*
- [ ] Push repository to GitHub, wire single-runner 5-target Go release workflow + provenance
- [ ] Finalize the `kvasir` woodcut/alchemical logo from local `notes/assets/` (borderless light/dark PNGs)
- [ ] Layer in Wave C empirical math once `events.jsonl` has real data: Thompson sampling routing (`§4.6`), correlated-miss diversity (`§4.8`), `kvasir dream` fixed-point compaction (`§3.3`), and `nociception` path hooks (`B-02`)
