---
name: go-property-and-trace-testing
description: >-
  Verify pure-Go (CGO_ENABLED=0) state machines, algebraic lattices, gates, and
  file-locked buses using property-based testing (stdlib testing.F and exhaustive
  enumeration; no third-party test deps), deterministic seeded action-sequence
  model tests with slice-deletion shrinking and simulated clocks/faults, and
  events.jsonl trace conformance against spec/PROTOCOL-V2.md.
license: MIT
metadata:
  methodology: Clean-room Kvasir skill combining stateful model-testing patterns (anomalyco/tear, MIT) and trace conformance checks for Go 1.27+.
---

# Go Property, Stateful Model & Trace Conformance Testing

Use this skill during **Step 3 (Go CLI & Wave B math packages)** whenever implementing or modifying `internal/model`, `internal/bus`, `internal/worktree`, or `events.jsonl` validators.

Unit tests check 3–5 hand-picked timelines. In a concurrent coordination bus, bugs hide in 15-step sequences of `claim -> sleep -> expire -> late renew -> deliver -> peer settle -> land` and boundary math edge cases.

## Layer 1 — Algebraic & Lattice Laws (`internal/model`)

Use Go's native `testing.F` (fuzzing with `testdata/fuzz/` corpus persistence) plus exhaustive enumeration where the domain is small (the `KV-09` lattice has 16 elements, so all `4,096` triples are checked in `< 1 ms`) to prove mathematical laws rather than single input/output pairs. Do not add `pgregory.net/rapid` (`MPL-2.0`, outside `AGENTS.md` §5):

1. **Evidence Product Lattice (`KV-09` — $\Phi \times \Gamma$):**
   - Partial order laws: reflexivity, antisymmetry, transitivity.
   - Lattice laws for `Meet` ($\sqcap$) and `Join` ($\sqcup$): idempotence, commutativity, associativity, absorption (`a ⊔ (a ⊓ b) == a`), and monotonicity (`a <= b => (a ⊓ c) <= (b ⊓ c)`).
2. **Integer Escalation Gate (`KV-07`):**
   - Monotonicity in severity weights, bounded non-negativity under integer floor decay `(v * leak_num) / leak_den`, exact reset to `0` on fire, zero float rounding drift, and mandatory hard-fire on `kvasir.toml`, `risk_paths`, `mode != "cruise"`, `round > 1`, `slice_loc > max_unverified_loc`, and `slice_files > max_unverified_files`.
3. **Path / Glob Disjointness (`KV-10`):**
   - Symmetry (`Overlap(A, B) == Overlap(B, A)`), case-folding symmetry (`strings.EqualFold`, `0 allocs/op`), path-normalization rejection of leading/trailing `/`, `.`, `..`, and wildcards, containment soundness (`touched_write ⊆ write_scope`), and `0 allocs/op` enforced via `testing.AllocsPerRun`.

## Layer 2 — Seeded Stateful Model Testing / DST (`internal/bus`)

Run randomized multi-actor action sequences against the **real** `internal/bus` implementation backed by `t.TempDir()`, `*os.Root`, and an injected `Clock` (`func() int64`):

1. **Injected Deterministic Clock & Faults:**
   - Never call `time.Now()` directly inside `internal/bus`; pass a `Clock` interface defaulting to `time.Now().UTC().UnixNano()` in production and a controllable simulated clock in tests (including backward NTP jumps to test `bus.last_now_ns` clamping and `human` `reset` rebasing, plus large forward jumps for lease expiry).
2. **Reference State-Machine Oracle & Built-In Shrinker:**
   - Maintain a tiny in-memory reference struct mirroring `spec/PROTOCOL-V2.md` (`0.1.2`) §4 & §5 (including `KV-19`'s `merge.lock` → `bus.lock` guard verification, snapshot binding, and commit re-checks).
   - On each generated step (`Open`, `Delegate`, `Claim`, `Renew`, `Deliver`, `Release`, `Fail`, `Expire`, `Settle`, `Rework`, `Land`, `Escalate`, `Halt`, `Resume`, `Reset`, `AdvanceClock`), apply the verb to the real file-backed bus and assert:
     - Return ok/error matches the reference oracle's guard evaluation.
     - `KV-21`..`KV-23` invariants hold on disk after **every** step (including `claimed_by == null` on all `ready` records, strict decrease of `Ω` / `Ψ`, and immutability of `{settled, escalated, dlq}` files).
     - Steps come from a seeded `math/rand/v2` source (`rand.New(rand.NewPCG(seed1, seed2))`). Include a ~15-line greedy slice-deletion shrinker right from the first `internal/bus` DST test (iteratively deleting step `i` whenever replaying the shorter sequence against a fresh `t.TempDir()` reproduces the failure) and print both `(seed1, seed2)` and the minimized step list.
3. **Concurrency, Lock-Order & Virtual-Clock Tests:**
   - Run parallel goroutines hammering real OS file locks (`merge.lock` → `bus.lock`) under `go test -race ./...` to verify atomic `temp -> fsync -> rename`, contiguous `seq`, and deadlock-free lock acquisition.
   - Use Go 1.27 `testing/synctest` (`synctest.Test`, `synctest.Wait`) to verify `internal/watch` lease sweeps and staggered `k * wake_grace_s` wake timers deterministically with zero real sleeps.

## Layer 3 — `events.jsonl` Trace Conformance (`KV-25`)

Build a standalone validator (`internal/bus/trace.go`, wired into `kvasir doctor` and tests) that replays any recorded `.kvasir/events.jsonl` file from empty initial state:
- Rejects non-contiguous `seq` (`1, 2, ...`), decreasing `ts_ns` (except immediately after a `human` `reset` event), regressed `claim_epoch`, illegal `from_status -> to_status` transitions, missing required §7 fields, or WIP counters inconsistent with active claims.
- Every stateful model test in Layer 2 MUST run the trace conformance validator on its resulting `events.jsonl` before exiting.
