# Kvasir Protocol v0.1 — Operational Limits & Implementation Notes

> Non-normative companion to [`spec/PROTOCOL-V2.md`](../spec/PROTOCOL-V2.md). Per Apache Iceberg `spec-review` (`SPEC-1.3`, `SPEC-1.4`), threat-model boundaries, single-user OS constraints, throughput trade-offs, and daemon recommendations live here rather than inside normative `KV-xx` rules.

---

## 1. Threat Model & Single-User Local CLI Boundaries (Poka-Yoke Rungs)

Kvasir v0.1 runs as a local single-user static CLI (`CGO_ENABLED=0`) coordinating cooperative-but-fallible AI model families on one workstation—**not** a multi-tenant kernel sandbox against adversarial processes:

1. **Declared caller identity (Rung 2 against mistakes, Rung 0 against spoofing):** Every CLI call receives the caller's declared actor ID (`claude`, `gemini`, `human`). Owner-only (`KV-01`), holder-only (`KV-13`), verifier-exclusion (`KV-11`), and human-only (`resume`, manual `reset`) guards prevent accidental cross-stepping, not an agent deliberately passing another actor's flag.
2. **Shared `.kvasir/` filesystem permissions & `kvasir doctor` (partial Rung 3 detection):** Because all families run under the developer's OS user, `.kvasir/*.json` is writable on disk. Today `kvasir doctor` loads the bus state and `kvasir.toml` and checks `.kvasir/events.jsonl` against the state machine (`KV-25`). It does not yet compare the replayed state with `.kvasir/*.json`. A hand edit to a state file that leaves the event log alone, such as raising `seq` or changing `mode` in `bus.json`, still reports `doctor: OK`. Replaying the log and comparing the result with the saved files remains the intended Rung 3 check.
3. **Out-of-repo holdouts & subprocess permissions (`KV-06`, `KV-19` — Rung 2 warning):** Storing `holdout_cmd` in `<UserConfigDir>/kvasir/holdouts.toml` and discarding stdout/stderr prevents accidental teaching-to-the-test and rework leakage. However, both agent shells and `integration_cmd` execute with the user's OS UID (including read access to `<UserConfigDir>`). Hard enforcement requires container or separate-UID worker sandboxing.
4. **Unvalidated actor obligations (`KV-02`, primary checkout, external `git merge`):** The bus cannot intercept direct filesystem reads of `.claude/` / `.gemini/`, edits to the primary working tree, or raw `git` commands run outside `kvasir`.
5. **Self-declared `evidence` & shallow approvals (`KV-09`, `KV-17`, `KV-18`):** The bus mechanically verifies diff footprints (`touched_write`), `integration_cmd`, and `holdout_cmd`, whereas `deliver` `evidence` (`fidelity`, `permanence`) and `touched_read` are actor assertions audited by cross-family `verify`. A rubber-stamp `verify` approval (`verdict == "approve"`) without real testing is caught downstream only by `integration_cmd` and `holdout_cmd`.

---

## 2. Accepted Operational Trade-Offs in v0.1

- **Cheap `halt` vs. unattended availability (`KV-08`):** Any registered family can trigger bus-wide `"incident"` mode with a non-empty reason, and only `human` can `resume`. One false alarm pauses unattended execution; `resume` logs `halt_confirmed: bool` so false-alarm rates are measured before narrowing freeze scope.
- **Any holder can `escalate` (`KV-20`):** A `claimed_by` worker escalating its slice transitions the entire stimulus (and non-terminal sibling slices) to `"escalated"` (Lean Andon cord). The `kvasir/<stm>/integration` branch is preserved for human inspection.
- **Bus-wide `merge.lock` serialization (`KV-03`, `KV-19`):** One `.kvasir/merge.lock` serializes `settle` and `land` test runs across all active stimuli. This avoids port/cache collisions and $O(k^2)$ CAS retries, at the cost of serializing integration throughput across concurrent stimuli (bounded per run by `limits.integration_timeout_s`).
- **Forward wall-clock jumps (`KV-04`, `KV-16`):** Clamping `bus_now_ns = max(utc_now_ns, bus.last_now_ns)` protects monotonic timestamps against backward NTP steps. If a faulty forward clock jump pushes `last_now_ns` into the future and the OS clock is later corrected backward, timers (`expire`, `ready_after_ns`, `drain_until_ns`) pause until real time catches up or `human` runs `reset`. Reset rebases `bus.last_now_ns = utc_now_ns`; from protocol `0.1.3` it also moves pending lease, ready and drain deadlines back by the same shift, so each keeps its remaining time instead of waiting out the skew (`KV-16`). `watch` should warn whenever `utc_now_ns < bus.last_now_ns` by more than one tick. Safety (`seq`, `claim_epoch`) is unaffected.
- **Unnormalized cross-stimulus `priority` (`KV-12`):** Each `stm.owner` sets `cost_of_delay` and `duration_est` on its own handoffs; cross-stimulus priority inflation is accepted in single-owner v0.1.
- **Promotion beyond `target_branch` (`KV-05`):** The bus writes only `refs/heads/kvasir/*` and `refs/heads/<bus.target_branch>`. Promoting `develop -> main` or tagging releases happens outside Kvasir via owner/CI workflows; external commits landing on `target_branch` are absorbed by `KV-19`'s CAS guard and `land` `sync` merge.

---

## 3. Daemon & Post-Escalation Recommendations

- **Watcher laptop-sleep grace (`watch` daemon):** Go's in-process monotonic clock pauses during sleep on macOS (`mach_absolute_time`) and Linux (`CLOCK_MONOTONIC`) while advancing on Windows (`_INTERRUPT_TIME`). In `kvasir watch`, if wall-clock elapsed time between consecutive ticks exceeds `3 * tick_s`, `watch` should suppress its `expire` sweep for `limits.wake_grace_s` so woken agents can `deliver` finished work before expiry.
- **Post-escalation check graduation (Thymic selection):** Because `"escalated"` is an absorbing terminal status on a stimulus (`KV-22`), post-mortem remediation happens in a follow-up stimulus or owner commit. Every resolved escalation should graduate a structural check (test, linter, schema/TLA+ guard—verified to **fail** pre-fix and **pass** on HEAD) or record an explicit `no_check_reason` (Poka-Yoke Rung 0).
- **Windows subprocess timeout cleanup (`GR-39`):** On Unix, `ExecRunner` isolates subprocesses with `Setpgid` and kills the entire process group on timeout. On Windows, `CREATE_NEW_PROCESS_GROUP` + `Process.Kill` terminates only the direct child; killing grandchildren (e.g. a `go test` spawned by a holdout script) requires a Job Object (`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` via `golang.org/x/sys/windows`), deferred until Windows daemon hosting is prioritized.
