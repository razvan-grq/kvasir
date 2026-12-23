# Kvasir Protocol v2 — Specification 0.2.0

- **Spec Version:** `0.2.0` | **Wire Schema:** `kvasir/v2` (v2 multi-family bus schema; initial specification release `0.1.0`, current release `0.2.0`) | **Status:** In review | **Targets:** Go (`CGO_ENABLED=0`) & TLA+
- The key words `MUST`, `MUST NOT`, `SHOULD`, and `SHOULD NOT` are to be interpreted as described in RFC 2119. When the bus *refuses* a call, it returns an error without mutating `.kvasir/` files, git refs, or `seq`, and appends no event (except pre-`claim` `expire` transitions under `KV-12`).

---

## 1. Topology, Isolation & Storage

- **`KV-01` (Symmetrical Stimulus Owner):** Any registered family initializes a stimulus (`STM-<nnnn>`) as `stm.owner` via `open`. The bus `MUST` refuse `delegate`, `rework`, and `land` under `stm` from any actor except `stm.owner`.
- **`KV-02` (Vendor Isolation):** *Actor obligation (unvalidated by bus):* A family `MUST NOT` read or write another family's private state directory (`.claude/`, `.gemini/`, `.codex/`, etc.) or mutate the primary checkout; cross-family state `MUST` pass solely through `.kvasir/` and git commits.
- **`KV-03` (Atomic State Store, Lock Order & Crash Recovery):** Bus state `MUST` live in `.kvasir/` (listed in `.git/info/exclude`) as UTF-8 JSON files (`bus.json`, `stimuli/<stm>.json`, `handoffs/<id>.json`, `dlq/<id>.json`) plus append-only `events.jsonl`, with zero database dependencies. Every state mutation, event append, and the single branch-ref update completing `land` `MUST` hold `.kvasir/bus.lock` (`flock`), writing JSON via same-directory temp file, `fsync`, and atomic rename. Where supported, writers `MUST` sync each affected parent directory and propagate failures. Only recovery of a persisted transaction can truncate an incomplete event tail. Before updating the target ref under `bus.lock`, `land` `MUST` persist `stm.pending_head`; on entering `bus.lock`, any verb observing non-null `stm.pending_head` `MUST` complete the recorded transition if `pending_head.commit` equals or is an ancestor of the current target. Otherwise it `MUST` clear the pending record. An ancestry error `MUST` preserve the record for retry. An unlocked ancestry check is valid only for the same pending commit and current head after reacquiring the lock. For a passing land, the bus `MUST` perform one final target checkout inspection under `bus.lock` immediately before updating the target ref and refuse if the target is checked out or the inspection fails. Except for this inspection and ref and configuration reads, all other git, build, `integration_cmd`, and `holdout_cmd` subprocesses `MUST NOT` run under `bus.lock`; `land` `MUST` hold `.kvasir/merge.lock` (`flock`) across worktree merge, `integration_cmd`, and `holdout_cmd`, acquiring locks strictly in order `merge.lock` then `bus.lock`. Every subprocess that `land` starts `MUST` inherit the locks held at that point, so that after a crash each lock stays held until the last such subprocess exits.
- **`KV-04` (Authoritative Order & Clamped UTC Clock):** Under `bus.lock`, the bus `MUST` assign contiguous `uint64` `seq` (`1, 2, ...`) to every event and compute `bus_now_ns = max(utc_now_ns, bus.last_now_ns)`, persisting `bus.last_now_ns = bus_now_ns` and setting event `ts_ns = bus_now_ns`. Ordering and fencing `MUST` use only `seq` and `claim_epoch`; clocks `MUST NOT` order events or gate `deliver` fencing.
- **`KV-05` (Worktree & Branch Isolation):** The bus `MUST` write git refs solely under `refs/heads/kvasir/*` and `refs/heads/<bus.target_branch>`. Every `claim` `MUST` create a dedicated `git worktree` on branch `kvasir/<stm>/<id>/e<claim_epoch>` starting from `h.delivered_commit` when non-null and from `h.base_commit` otherwise. On rework after a failed land, the prior delivery remains the branch starting point and the new pinned base governs the diff under `KV-17`.

---

## 2. Configuration (`kvasir.toml`, Holdouts) & Operating Modes

```toml
target_branch = "main"
integration_cmd = ["go", "test", "./..."]
notify_cmd = ["kvasir-notify"]         # optional alert hook on halt / escalate
risk_paths = ["auth/**", "crypto/**", "internal/bus/**"]
risk_min_evidence   = { fidelity = "reproduced", permanence = "automated" }
verify_min_evidence = { fidelity = "read", permanence = "none" }

[verify]
test_paths = ["**/*_test.go", "tests/**"]

[limits]
max_active_stimuli = 8
default_claim_ttl_s = 1800
lease_cap_s = 7200                     # L_max claim-epoch cap
max_renewals = 16                      # renewal cap per claim_epoch
default_max_rounds = 2
hard_max_rounds = 3                    # R_max ceiling
max_reoffers = 3
base_backoff_s = 5
wake_grace_s = 15
integration_timeout_s = 600
drain_trigger_reoffers = 6

[gate]                                 # integer tenths; leak ratio = leak_num / leak_den
leak_num = 1
leak_den = 2                           # 0 <= leak_num < leak_den
threshold = 40
max_unverified_loc = 400
max_unverified_files = 8
weights = { low = 10, medium = 40, high = 100 }

[families.claude]
max_wip = 2
wake_cmd = ["claude-wake"]

[families.gemini]
max_wip = 2
wake_cmd = ["gemini-wake"]

[roles]                                # default ranked failover by handoff kind
implement = ["gemini", "claude"]
verify    = ["claude", "gemini"]
tiebreak  = ["claude", "gemini"]

[capabilities.core]                    # optional per-capability role/evidence overrides
implement = ["gemini", "claude"]
verify    = ["claude", "gemini"]
min_evidence = { fidelity = "reproduced", permanence = "automated" }
```

- **`KV-06` (Configuration & External Holdout Validity):** The bus `MUST` read and validate `kvasir.toml` from the commit at `refs/heads/<bus.target_branch>` HEAD (`target_branch` matching `bus.target_branch`). `kvasir.toml` `MUST` define $\ge 2$ `families` (`max_wip >= 1`, non-empty `wake_cmd`), `[roles]` with duplicate-free non-empty `implement`, `verify`, and `tiebreak` lists of registered family IDs, optional `capabilities.<tag>` overrides (`ranked(c, k)` resolves `capabilities[c][k]`, or `roles[k]` if missing), optional `verify.test_paths` (if missing, assumed `[]`), optional `notify_cmd` (if missing, assumed `null`), optional `risk_min_evidence` (if missing, assumed `("reproduced", "automated")`), optional `verify_min_evidence` (if missing, assumed `("read", "none")`), non-empty `integration_cmd`, `gate` (integers with `0 <= leak_num < leak_den`, non-negative `threshold`, positive `max_unverified_loc`, `max_unverified_files`, and `weights`), and positive integer `limits` (`default_claim_ttl_s <= lease_cap_s`, `default_max_rounds <= hard_max_rounds`). If `risk_paths` is non-empty, every `verify` list `MUST` contain $\ge 2$ families. Optional owner-authored `holdout_cmd` (`string[]`) `MUST` reside outside the repository in `<UserConfigDir>/kvasir/holdouts.toml` keyed by canonical repository path and `MUST NOT` appear in `kvasir.toml`.
- **`KV-07` (Operating Modes & Integer Escalation Gate):** `bus.mode` `MUST` be `"cruise"`, `"strict"`, or `"incident"` (initialized to `"cruise"` in `bus.json`). Per capability $a$, `bus.gates[a].v` is a non-negative integer (initially `0`). On `implement` `deliver` with capability $a$, $v_a' = \lfloor (v_a \cdot \text{leak\_num}) / \text{leak\_den} \rfloor + \sum_{x \in h.\text{findings}} w(\text{sev}(x))$; the gate fires iff `kvasir.toml` is matched by `h.write_scope` or `h.touched_write`, `h.write_scope` or `h.touched_write` overlaps `risk_paths`, `bus.mode != "cruise"`, `h.round > 1`, `h.has_binary == true`, `h.slice_loc > gate.max_unverified_loc`, `h.slice_files > gate.max_unverified_files`, or $v_a' \ge \text{gate.threshold}$, setting `h.requires_verify = true` and `bus.gates[a].v = 0` on fire, or `h.requires_verify = false` and `bus.gates[a].v = v_a'` otherwise. On `verify` `deliver` with `verdict == "reject"`, `bus.gates[a].v` increases by $\sum_{x \in h.\text{findings}} w(\text{sev}(x))$. In `"incident"` mode, the bus `MUST` refuse `open`, `delegate`, `claim`, `rework`, and `land`, accepting only `renew`, `deliver`, `fail`, `release`, `expire`, `escalate`, `halt`, `reset`, and `human` `resume`.
- **`KV-08` (Universal Halt Authority):** The bus `MUST` accept `halt(stm, reason)` (`stm: string | null`, non-empty `reason: string`) from any registered family, setting `bus.mode = "incident"` and persisting `bus.halt = {caller, stm, reason, seq}` in `bus.json` (a `halt` during `"incident"` overwrites `bus.halt` while `events.jsonl` retains both events). `resume(mode, halt_confirmed, reason)` by `human` (`mode in {"cruise", "strict"}`, non-empty `reason`) sets `bus.mode = mode`, `bus.halt = null`, and `bus.resumed_at_ns = bus_now_ns`. *Recommendation:* when `notify_cmd` is configured, `watch` `SHOULD` execute `notify_cmd` on `halt` and on stimulus escalation.

---

## 3. Data Model, Evidence Lattice & Scopes

| Record / Type | Required Fields & JSON Types |
|---|---|
| **Enums & Value Types** | `Mode: "cruise" \| "strict" \| "incident"`; `StimulusStatus: "active" \| "settled" \| "escalated"`; `HandoffStatus: "ready" \| "claimed" \| "delivered" \| "settled" \| "escalated" \| "dlq"`; `HandoffKind: "implement" \| "verify" \| "tiebreak"`; `Verdict: "approve" \| "reject"`; `Fidelity: "none" \| "read" \| "reproduced" \| "live"`; `Permanence: "none" \| "manual" \| "automated" \| "runtime"`; `Evidence: {fidelity: Fidelity, permanence: Permanence}`; `Finding: {id: string, path: string, severity: "low" \| "medium" \| "high", confirmed: bool \| null}`; `PendingHead: {ref: string, base: string, commit: string, handoff_id: string}` |
| **Bus** (`bus.json`) | `seq: uint64`, `target_branch: string`, `mode: Mode`, `last_now_ns: int64`, `drain_until_ns: int64`, `resumed_at_ns: int64`, `gates: map<string, {v: int}>`, `halt: {caller: string, stm: string \| null, reason: string, seq: uint64} \| null` |
| **Stimulus** (`stimuli/<stm>.json`) | `id: string`, `owner: string`, `status: StimulusStatus`, `landed_commit: string \| null`, `pending_head: PendingHead \| null`, `created_seq: uint64` |
| **Handoff** (`handoffs/<id>.json`; moved to `dlq/<id>.json` at `status == "dlq"`) | `id: string`, `stm: string`, `parent_id: string \| null`, `dedupe_key: string`, `kind: HandoffKind`, `capability: string`, `prefer_family: string \| null`, `exclude_families: string[]`, `tried_families: string[]`, `base_commit: string`, `reproducer_commit: string \| null`, `failed_land_base: string \| null`, `write_scope: string[]`, `read_scope: string[]`, `priority: {cost_of_delay: int, duration_est: int}`, `round: int`, `max_rounds: int`, `child_budget: int`, `reoffer_count: int`, `claim_epoch: uint64`, `lease_cap_s: int64`, `claim_ttl_s: int64`, `claimed_by: string \| null`, `claimed_at_ns: int64 \| null`, `lease_expires_at_ns: int64 \| null`, `ready_since_ns: int64`, `ready_after_ns: int64`, `renew_count: int`, `status: HandoffStatus`, `requires_verify: bool`, `verdict: Verdict \| null`, `findings: Finding[]`, `delivered_commit: string \| null`, `touched_write: string[]`, `touched_read: string[]`, `slice_files: int`, `slice_loc: int`, optional `has_binary: bool`, `evidence: Evidence`, `created_seq: uint64` |

- **`KV-09` (Product Evidence Lattice):** `Evidence` `MUST` use component-wise partial order on `Fidelity` (`none < read < reproduced < live`) $\times$ `Permanence` (`none < manual < automated < runtime`) with component-wise maximum (`join`). For `kind == "implement"`, `min_evidence(h)` `MUST` be `join(capabilities[c].min_evidence, ("reproduced", "automated"))` (omitting `capabilities[c].min_evidence` if unset), raised to `join(..., risk_min_evidence)` whenever `h.write_scope` or `h.touched_write` overlaps `risk_paths`; for `verify` and `tiebreak`, `min_evidence(h)` `MUST` be `verify_min_evidence`.
- **`KV-10` (Scope Syntax):** Every entry in `write_scope`, `read_scope`, and `risk_paths` `MUST` be a normalized repo-relative file path (`a/b.go`, without leading `/`, trailing `/`, `.` or `..` segments, or wildcards) or directory prefix (`dir/**`, non-empty `dir` without wildcards); two entries overlap iff, after case folding, they are equal or one is `d/**` and the other equals `d` or begins with `d/`. Entries in `verify.test_paths` `MUST` be `file`, `dir/**`, or `**/*<suffix>` (non-empty `<suffix>` without `/`), matched case-folded against file paths. `implement` handoffs `MUST` set `parent_id = null` and non-empty `write_scope`; for `verify` and `tiebreak` handoffs, `stm.owner` `MUST` set `write_scope` at `delegate` (before the reviewer writes files) to entries (`file` or `dir/**`, such as a directory prefix under `verify.test_paths`, or `[]` when adding no files) wholly contained within `verify.test_paths`.
- **`KV-11` (Idempotency, Review Lineage & Root-Counted Rounds):** On a duplicate `(stm, dedupe_key)` call, `delegate` `MUST` return the existing handoff without mutating state, git refs, or `seq` and without appending an event. `delegate` `MUST` refuse a new handoff if `ranked(h.capability, h.kind) \ h.exclude_families` is empty or (for `implement`) `stm` already has an `implement` handoff in any status. A stimulus therefore has one `implement` handoff `h`, which `rework` mutates in place. Larger work becomes several stimuli. `implement` handoffs `MUST` set `round = 1` on `delegate`, satisfy `1 <= round <= max_rounds <= limits.hard_max_rounds`, set `base_commit = head(bus.target_branch)`, and initialize `child_budget = 2`. Child handoffs (`parent_id != null`) are `verify` and `tiebreak` only and `MUST` reference a `delivered` `implement` `parent_id = p.id` in `stm` with `p.failed_land_base == null`, setting `base_commit = p.delivered_commit`, `round = p.round`, `max_rounds = p.max_rounds`, and `child_budget = 0`: `verify` requires `p.child_budget == 2`, `p.claimed_by in h.exclude_families`, and sets `p.child_budget = 1`; `tiebreak` requires `p.child_budget == 1`, a `settled` `verify` `v` with `v.parent_id == p.id && v.round == p.round && v.base_commit == p.delivered_commit`, `{p.claimed_by, v.claimed_by} ⊆ h.exclude_families`, and sets `p.child_budget = 0`.

---

## 4. Shared Queue, Leases, Fencing & State Machines

### 4.1 Handoff Transitions

| From | Verb | Actor | Guards | To & State Mutation |
|---|---|---|---|---|
| *(new)* | `delegate` | `stm.owner` | `stm.status == "active"`; `KV-01`, `KV-07`, `KV-10`..`KV-12`, `KV-16` | `ready` (`claim_epoch = 0`, `reoffer_count = 0`, `tried_families = []`, `slice_files = 0`, `slice_loc = 0`, `ready_since_ns = bus_now_ns`, `ready_after_ns = bus_now_ns`, `created_seq = seq`) |
| `ready` | `claim` | family `f` | `stm.status == "active"`; `KV-07`, `KV-12`, `KV-16`; `bus_now_ns >= ready_after_ns` | `claimed` (`claimed_by = f`, `claim_epoch += 1`, `KV-05`, `KV-14`) |
| `claimed` | `renew` | `claimed_by` | `KV-13`, `KV-14` | `claimed` (`lease_expires_at_ns` updated, `renew_count += 1`) |
| `claimed` (`implement`) | `deliver` | `claimed_by` | `KV-13`, `KV-17`; `verdict == null` | `delivered` (`delivered_commit`, `touched_*`, `slice_files`, `slice_loc`, `evidence`, `findings`, `KV-07` `requires_verify`) |
| `claimed` (`verify \| tiebreak`) | `deliver` | `claimed_by` | `KV-13`, `KV-17`; `verdict in {"approve", "reject"}` | `settled` (`delivered_commit`, `touched_*`, `slice_files`, `slice_loc`, `evidence`, `verdict`, `findings`, worktree pruned, `KV-07`) |
| `claimed` | `release` / `fail` | `claimed_by` | `KV-13` | `ready` (with backoff) or `dlq` (`KV-15`) |
| `claimed` | `expire` | `bus` | `bus_now_ns >= lease_expires_at_ns` | `ready` (with backoff) or `dlq` (`KV-15`) |
| `delivered` (`implement`) | `land` | `stm.owner` | `stm.status == "active"`; no `ready \| claimed` review for `(h.id, h.round)`; `h.failed_land_base == null`; `KV-07`, `KV-18`, `KV-19` | `settled` (`bus.target_branch` updated, `stm: settled`, worktrees/review refs pruned), or `delivered` (`h.failed_land_base` set on failed merge or test run, `KV-19`) |
| `delivered` (`implement`) | `rework` | `stm.owner` | `stm.status == "active"`; no `ready \| claimed` review for `(h.id, h.round)`; `round < max_rounds`; `KV-07` | `ready` (`base_commit` per `KV-17`, `round += 1`, `child_budget = 2`, `requires_verify = false`, `failed_land_base = null`, `reproducer_commit` per `KV-18`, `claimed_by = null`, `claimed_at_ns = null`, `lease_expires_at_ns = null`, `reoffer_count = 0`, `tried_families = []`, `ready_since_ns = bus_now_ns`, `ready_after_ns = bus_now_ns`) |
| `ready \| claimed \| delivered` | `escalate` | `stm.owner` / `human` / `claimed_by` | `KV-13` if caller is `claimed_by` | `escalated` (`stm.status = "escalated"`, all `{ready, claimed, delivered}` handoffs in `stm` -> `escalated`, `KV-20`) |

### 4.2 Stimulus & Bus Transitions

| Scope & From | Verb | Actor | Guards | To & State Mutation |
|---|---|---|---|---|
| *(new)* | `open` | family `f` | `KV-01`, `KV-07`; `stm` ID unused; `active` stimuli count `< limits.max_active_stimuli` | `stm: active` (`owner = f`, `landed_commit = null`, `pending_head = null`, `created_seq = seq`) |
| `stm: active` | `land` | `stm.owner` | §4.1 `land` of the `implement` handoff in `stm` | `stm: settled` when that handoff settles, otherwise unchanged |
| `stm: active` | `escalate` | `stm.owner` / `human` | `handoff_id == null` | `stm: escalated` (all `{ready, claimed, delivered}` handoffs in `stm` -> `escalated`, `KV-20`) |
| `bus: any` | `halt` | family `f` | `KV-08` | `bus.mode = "incident"`, `bus.halt` persisted |
| `bus: incident` | `resume` | `human` | `KV-08`; target `mode in {"cruise", "strict"}` | `bus.mode = mode`, `bus.halt = null`, `bus.resumed_at_ns = bus_now_ns` |
| `bus: any` | `reset` | `human` / `bus` | `KV-16` | `bus.drain_until_ns` updated; `human` `reset` rebases `bus.last_now_ns = utc_now_ns` |

The bus `MUST` refuse any verb call whose current state, actor, or guards do not match an enabled row in §4.1 or §4.2.

- **`KV-12` (Shared Capability Pool, Eligibility, WIP Caps & WSJF Dispatch):** All `ready` handoffs share one pool. `delegate` `MUST` refuse when `priority.cost_of_delay < 0` or `priority.duration_est < 1`. Family `f` is eligible for `h` iff `f in ranked(h.capability, h.kind) \ (h.exclude_families U h.tried_families)` and `f`'s `claimed` count is `< families[f].max_wip`. `claim(f)` `MUST` first record `expire` on any `claimed` handoff with `bus_now_ns >= lease_expires_at_ns` (these `expire` transitions stand whatever `claim`'s outcome), then claim the eligible `ready` handoff (`stm.status == "active"`, `bus_now_ns >= h.ready_after_ns`) maximizing `cost_of_delay / duration_est` (ties: `prefer_family == f`, `f`'s index in `ranked(h.capability, h.kind)`, lowest `h.created_seq`), or refuse if none exists. *Recommendations:* `watch` `SHOULD` wake the family at index `k` of the currently eligible under-WIP list (`prefer_family` first if eligible, else `ranked` order) once `bus_now_ns - max(h.ready_since_ns, h.ready_after_ns, bus.drain_until_ns, bus.resumed_at_ns) >= k * limits.wake_grace_s * 1e9`, and `SHOULD` wake `stm.owner` whenever an `stm` handoff enters `delivered` or `dlq`, a review settles, or a `land` fails.
- **`KV-13` (Monotonic Epoch Fencing):** `claim_epoch` `MUST` start at `0`, increment by `1` on every `claim`, and `MUST NOT` reset on `rework`. The bus `MUST` refuse `renew`, `deliver`, `fail`, `release`, and `claimed_by`-initiated `escalate` unless caller `claim_epoch == h.claim_epoch` and `actor == h.claimed_by`.
- **`KV-14` (Claim Lease & Hard Renewal Cap `L_max`):** `claim` `MUST` set `claimed_at_ns = bus_now_ns`, `lease_expires_at_ns = min(claimed_at_ns + claim_ttl_s * 1e9, hard_deadline)` where derived `hard_deadline = claimed_at_ns + lease_cap_s * 1e9` (`claim_ttl_s <= lease_cap_s <= limits.lease_cap_s`), and `renew_count = 0`. While `h.status == "claimed"` and `KV-13` holds, `deliver` `MUST` succeed regardless of `bus_now_ns`, and the bus `MUST` refuse `renew` iff `bus_now_ns >= lease_expires_at_ns` or `bus_now_ns >= hard_deadline` or `renew_count >= limits.max_renewals` (else setting `lease_expires_at_ns = min(bus_now_ns + claim_ttl_s * 1e9, hard_deadline)`).
- **`KV-15` (Bounded Rotation, Backoff & DLQ):** `expire`, `fail`, and `release` (with optional `retry_after_s`, clamped to `[0, limits.default_claim_ttl_s]` and assumed `0` if omitted) `MUST` add `claimed_by` to `tried_families` and increment `reoffer_count`. Let `base_eligible = ranked(h.capability, h.kind) \ h.exclude_families`. If `reoffer_count <= limits.max_reoffers` and `base_eligible` is non-empty, `h` `MUST` return to `ready` (`claimed_by = null`, clearing `tried_families = []` whenever `base_eligible \ tried_families` is empty, `ready_since_ns = bus_now_ns`, and `ready_after_ns = max(bus.drain_until_ns, bus_now_ns + max(retry_after_s, min(limits.default_claim_ttl_s, limits.base_backoff_s * 2^(reoffer_count - 1))) * 1e9)`); else `h` `MUST` move to `.kvasir/dlq/<id>.json` (`status = "dlq"`).
- **`KV-16` (Metastable Drain & Clock Rebase):** `human`-issued `reset` `MUST` be refused unless `bus_now_ns >= bus.drain_until_ns` and either `utc_now_ns < bus.last_now_ns` or $\ge 1$ handoff is `claimed` or has `reoffer_count > 0`; when accepted, `human` `reset` rebases `bus.last_now_ns = utc_now_ns` and sets `bus.drain_until_ns = bus.last_now_ns + limits.default_claim_ttl_s * 1e9` in the same transaction as the following timestamp changes. Let `shift = bus_now_ns - utc_now_ns` using the pre-reset clamped clock. The bus `MUST` subtract `shift` from `claimed_at_ns` and `lease_expires_at_ns` on claimed handoffs, from `ready_since_ns` and `ready_after_ns` on ready handoffs, and from `bus.resumed_at_ns` for wake grace. Clamp each result except `claimed_at_ns` at zero. This preserves the remaining lease, hard cap and backoff. An overdue lease remains overdue. The reset event uses the pre-reset time. Automatic `bus` `reset` triggers when `bus_now_ns >= bus.drain_until_ns` and the event suffix since the latest human reset, including pending events, contains $\ge$ `limits.drain_trigger_reoffers` `expire` or `fail` events with `ts_ns >= bus_now_ns - limits.default_claim_ttl_s * 1e9`, setting `bus.drain_until_ns = bus_now_ns + limits.default_claim_ttl_s * 1e9`. While `bus_now_ns < bus.drain_until_ns`, the bus `MUST` refuse `delegate` and `claim`.

---

## 5. Delivery, Verification, Holdouts & Landing

- **`KV-17` (Delivery Commit Guards):** On `rework` with a non-null `failed_land_base`, the bus `MUST` pin `h.base_commit` to `head(bus.target_branch)` under `bus.lock` before clearing the failure. Other reworks preserve the base. All reworks preserve the previous delivery. *Actor obligation (unvalidated by bus)* — When the pinned base is missing from the prior delivery, the reworker `MUST` incorporate that exact commit before testing. The bus `MUST` refuse `deliver` unless (1) `KV-13` holds, (2) the proposed commit descends from both `h.base_commit` and any previous `h.delivered_commit` (equality counts), the diff `h.base_commit..delivered_commit` satisfies `touched_write ⊆ h.write_scope` (both paths of a rename count, changes to symlinks or gitlinks are refused, and `slice_loc` counts only added and deleted text lines), and for `verify`/`tiebreak` every changed file in `h.base_commit..delivered_commit` has diff status `A` (added) under `verify.test_paths`; (3) `evidence >= min_evidence(h)` (`KV-09`); and (4) `verdict` is `null` for `implement` or `"approve" | "reject"` for `verify`/`tiebreak`.
- **`KV-18` (Cross-Family Verification Predicate):** When `h.requires_verify` is `true` on `implement` handoff `h`, the review gate is satisfied iff there exists a `settled` review `r` (`r.parent_id == h.id`, `r.round == h.round`, `r.base_commit == h.delivered_commit`) where `r` is the `settled` `tiebreak` if one exists for `(h.id, h.round)` and the `verify` otherwise, `r.verdict == "approve"`, and it is not the case that the `verify` has `verdict == "reject"` with `evidence.fidelity >= "reproduced"` while the `tiebreak` has `evidence.fidelity == "read"`. The bus `MUST` refuse to land `h` when `h.requires_verify` is `true` and this predicate does not hold; when `h.requires_verify` is `false`, `settled` reviews for `(h.id, h.round)` do not gate `land` regardless of `verdict`. When the review gate is unsatisfied after a `settled` review (including when `ranked(h.capability, "tiebreak") \ {h.claimed_by, v.claimed_by}` is empty), `rework(h)` (`round < max_rounds`) `MUST` set `h.reproducer_commit` to the rejecting review's `delivered_commit` when its `touched_write` is non-empty, retaining that git ref until `h` is terminal.
- **`KV-19` (Serialized Integration, Holdouts & `land`):** `land(stm)` integrates the `implement` handoff `h` of `stm` in one operation. No commit reaches `bus.target_branch` that did not pass the checks at exactly that commit.
  1. **Guards:** The bus `MUST` acquire `merge.lock`, then under `bus.lock` verify `KV-18` and §4 guards and record `E_0 = h.claim_epoch`, `B_0 = h.child_budget`, and `T = head(bus.target_branch)` (on guard failure, release both locks and refuse), and then release `bus.lock`.
  2. **Merge and checks:** Holding `merge.lock`, the bus `MUST` merge `h.delivered_commit` and `delivered_commit` of approving `settled` reviews for `(h.id, h.round)` onto `T` in an integration worktree, producing `M` (counting a textual merge conflict as a failed run). When the merge is clean, it `MUST` execute `integration_cmd` (plus `holdout_cmd`, discarding output, whenever `h.write_scope` or `h.touched_write` overlaps `risk_paths` and `holdout_cmd` is configured, where exit code `0` sets `holdout_passed = true`), terminating any command exceeding `limits.integration_timeout_s` as failed. A command that cannot start is not a failed run: `land` `MUST` return an error and record no failure.
  3. **Commit:** Under `bus.lock`, the bus `MUST` re-check `bus.mode != "incident"`, `stm.status == "active"`, `h.status == "delivered"`, `h.claim_epoch == E_0`, `h.child_budget == B_0`, no `ready | claimed` review for `(h.id, h.round)`, and `head(bus.target_branch) == T` (refusing on mismatch). If the merge and all executed commands passed, it `MUST` persist `stm.pending_head = {ref: "refs/heads/" + bus.target_branch, base: T, commit: M, handoff_id: h.id}`, CAS-advance `bus.target_branch` from `T` to `M`, set `h.status = "settled"`, `stm.status = "settled"`, `stm.landed_commit = M`, and `stm.pending_head = null`, and prune `h`'s worktrees/review refs. Otherwise it `MUST` set `h.failed_land_base = T` (`h.status` remains `"delivered"`), which blocks `land` until `rework`.
- **`KV-20` (Stimulus Completion & Escalation Cascade):** A stimulus transitions to `settled` solely via `land` (`KV-19`), and every `settled` stimulus `MUST` satisfy: its `implement` handoff is `settled`, `bus.target_branch` contains that handoff's `delivered_commit`, and no handoff in `stm` is in `{ready, claimed, delivered, escalated}`. An `implement` handoff in `dlq` leaves `escalate` as the only owner verb. Whenever `escalate` runs under `stm`, `stm.status` `MUST` become `"escalated"` and every `{ready, claimed, delivered}` handoff in `stm` `MUST` transition to `"escalated"` in the same atomic step.

---

## 6. Formal Invariants (TLA+ & Property-Test Targets)

- **`KV-21` (Exclusive Holder & Monotonic Epochs — Safety):** At every `seq`, for each handoff `h`, at most one `(actor, claim_epoch)` pair satisfies `KV-13`, `h.claim_epoch` `MUST` be non-decreasing, and distinct `claim` transitions on `h` `MUST` assign strictly increasing `claim_epoch` values.
- **`KV-22` (Epoch Fence & Absorbing Terminals — Safety):** Calls with `claim_epoch != h.claim_epoch` `MUST NOT` mutate a `claimed` handoff or `bus.target_branch`; `{settled, escalated, dlq}` on handoffs and `{settled, escalated}` on stimuli `MUST` have zero outgoing transitions, remain immutable once entered, and occur $\le 1$ time per record.
- **`KV-23` (Single Slice & Termination — Safety):** A stimulus `MUST` have at most one `implement` handoff, active stimuli `MUST` not exceed `limits.max_active_stimuli`, and every post-`open` stimulus-scoped transition `MUST` strictly decrease $\Omega(\text{stm}) = \bigl(\mathbf{1}[\text{stm has no implement handoff}],\; \mathbf{1}[\text{stm.status} = \text{active}],\; \Psi(\text{stm}),\; \mathbf{1}[h.\text{failed\_land\_base} = \text{null}]\bigr)$ where $\Psi(\text{stm}) = \{\!\{ (R_{\max} - r,\; 2 - \text{stage},\; \text{child\_budget},\; M_{\text{reoffer}} - \text{reoffer\_count},\; \text{phase},\; M_{\text{renew}} - \text{renew\_count}) \}\!\}$ over non-terminal handoffs (`stage`: `implement=0, verify=1, tiebreak=2`; `phase`: `ready=2, claimed=1, delivered=0`) under lexicographic and Dershowitz–Manna multiset order.
- **`KV-24` (Progress & Convergence — Liveness):** Outside `"incident"` mode, assuming finitely many stimuli arrive via `open` (bounding higher-priority `KV-12` arrivals), under weak fairness of `claim`, `expire` (via `watch` or subsequent `claim`), `deliver`, non-`escalate` `stm.owner` verbs (`delegate`, `rework`, `land`), `stm.owner` or `human` `escalate` when no non-`escalate` `stm.owner` verb is enabled, and drain expiry, with $\ge 1$ healthy eligible family per active `(capability, kind)`: (**L1**) every `ready` handoff `MUST` leave `ready`, and (**L2**) every stimulus `MUST` reach `settled` or `escalated`.

---

## 7. Telemetry Schema (`events.jsonl`)

- **`KV-25` (Append-Only Telemetry & Trace Conformance):** Every state-mutating verb (`open`, `delegate`, `claim`, `renew`, `deliver`, `release`, `fail`, `expire`, `rework`, `land`, `escalate`, `halt`, `resume`, `reset`, including failed `land` runs) `MUST` append one JSON line to `.kvasir/events.jsonl` under `bus.lock` matching the schema below. Trace validators `MUST` refuse traces with non-contiguous `seq`, decreasing `ts_ns` (except on the event immediately following a `human` `reset` event), an epoch inconsistent with `KV-13`, an event mode inconsistent with the post-transition mode, missing transition states outside initial creation or reset, or any §4 violation. Escalation terminates every active handoff of the stimulus in the replay. A `land` event names the `implement` handoff, and a settling one also settles its stimulus. Bus state and traces written under 0.1.x are not readable under 0.2.0.

| Scope | Required Fields & JSON Types |
|---|---|
| **Every Event** | `seq: uint64`, `ts_ns: int64`, `verb: string`, `stm: string \| null`, `handoff_id: string \| null`, `kind: HandoffKind \| null`, `capability: string \| null`, `actor: string`, `from_status: string \| null`, `to_status: string \| null`, `round: int \| null`, `claim_epoch: uint64 \| null`, `reoffer_count: int \| null`, `mode: Mode`, `stm_wip: int \| null`, `family_wip: map<string,int>` |
| **Binary changes** | On `deliver` and corresponding `land`, `has_binary: bool` records a binary change reported by Git numstat. The bus `MUST` set it to true for any binary change, forcing verification of an implementation under KV-07. Absence defaults to false. |
| **Rework following failed land** | `rework_base: string` records the pinned target commit. Its presence requires a prior failed land on this delivery. |
| **Land base** | `land_base: string` on `land` records the target commit `T` that the delivery was merged onto (`KV-19`). |
| **Human reset** | `clock_shift_ns: int64` records the nonnegative shift under `KV-16`. It cannot exceed `ts_ns`. The following timestamp is at least `ts_ns - clock_shift_ns`. |
| **`claim`** | `claim_rank: int` (index of `actor` in `ranked(h.capability, h.kind) \ h.exclude_families`) |
| **`resume`** | `halt_confirmed: bool`, `reason: string` |
| **`deliver` & `land`** (`branch_age_s` also on `escalate` and `to_status == "dlq"`) | `read_scope: string[]`, `write_scope: string[]`, `touched_read: string[]`, `touched_write: string[]`, `evidence: Evidence`, `verdict: Verdict \| null`, `setup_ms: int64`, `wall_ms: int64`, `tokens_in: int64`, `tokens_out: int64`, `slice_files: int`, `slice_loc: int`, `first_pass: bool` (`settled` at `round == 1` with zero `rework`), `branch_age_s: int64`, `holdout_passed: bool \| null`, `holdout_failed_count: int \| null`, `integration_passed: bool \| null`, `findings: Finding[]`, `open_high_findings: int` |
