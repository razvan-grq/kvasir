<p align="center">
  <img src="docs/assets/kvasir-dark.png" alt="Kvasir" width="160" />
</p>

# Kvasir

A local-first, capability-routed async coordination bus for running **2, 3, or N independent AI model families** (e.g., Gemini/Antigravity, Claude, Codex, local models) together on real software repositories—without forcing them into one monolith or synchronous review ping-pong.

> **Why "Kvasir"?** In Norse mythology, Kvasir was born from the peace truce between two rival tribes of gods (Æsir and Vanir) who combined their wisdom without merging their realms—and his knowledge was later distilled into the Mead of Poetry.

## Core Design Principles

1. **Symmetrical front door:** Any family can receive an external stimulus (owner request, failing CI run, live bug) and become the **Stimulus Owner** for that thread.
2. **Autonomous ownership by default (not ping-pong):** The Stimulus Owner splits work into independent slices and delegates slices to whichever family is strongest for each capability—on isolated `git worktree` branches—while continuing its own work in parallel.
3. **"Check my homework" only on stall or escalation:** Cross-family review is reserved for high-risk paths or when a family fails to converge within its round budget (with 3 families, the third can act as an independent tiebreaker). Every resolved stall distills a concrete lesson (executable check, spec rule, or playbook).
4. **Strict vendor isolation:** Each family keeps its own private state (`.claude/`, `.gemini/`, etc.) and internal planner + Tier 1/2/3 subagents. Only explicit, typed handoffs cross the shared bus.
5. **Plain systems English on the outside:** Neuroscience and distributed systems are used as a two-way design backlog ([docs/VOCABULARY.md](docs/VOCABULARY.md)), while the CLI, schema, and prompts stay in plain systems terminology.

## Repository Layout

- [AGENTS.md](AGENTS.md) — shared, vendor-neutral workspace rules across AI model families
- [spec/PROTOCOL-V2.md](spec/PROTOCOL-V2.md) — frozen v0.1.2 protocol specification (`KV-01`..`KV-25`, Go- and TLA+-ready)
- [spec/tla/](spec/tla/) — Step 2 TLA+ formal specification (`KvasirProtocol.tla`), 11 baseline `.cfg` suites (`baselines/`), 20 single-guard mutation controls (`mutations/`), and `verify.sh`
- [TODO.md](TODO.md) — staged checklist from v1 seed to standalone CLI & second-repo validation
- [scripts/](scripts/) — repo git hooks (`commit-msg`, `install-hooks.sh`) enforcing Conventional Commits after Commit #1
- [.agents/skills/](.agents/skills/) — 13 shared workspace skills: spec/state-machine/STPA audits, TLA+ (`verify-kvasir-protocol`), Go `1.27+` (`go-kvasir`), CLI (`better-cli`), Poka-Yoke, Go property/DST, Conventional Commits, CAPA, and `change-card`
- [docs/PROTOCOL-NOTES.md](docs/PROTOCOL-NOTES.md) — non-normative v0.1 threat-model boundaries, operational trade-offs, and watcher recommendations
- [docs/TLA-REPORT.md](docs/TLA-REPORT.md) — Step 2 TLC verification report against `0.1.2` (18.5M+ distinct states across 11 suites & both liveness readings, 20 single-guard mutation controls)
- [docs/ARCHITECTURE-V2.md](docs/ARCHITECTURE-V2.md) — N-family capability-routed bus, worktree isolation, and zero-LLM gateway wake design
- [docs/FORMAL-MODEL.md](docs/FORMAL-MODEL.md) — set-theoretic, control, queueing, Lean/flow, and algebraic model ($\Phi \times \Gamma$ lattice, integer gate, $\Omega$/Dershowitz–Manna termination, $\mu$ domain maps)
- [docs/GLOSSARY.md](docs/GLOSSARY.md) — plain-English human glossary for every systems, math, verification, queueing, safety, and Lean/bio term
- [docs/VOCABULARY.md](docs/VOCABULARY.md) — living neuro + Lean/TPS ↔ distributed-systems design backlog with formal $\mu$ math-object mappings
- [docs/COLD-BACKLOG.md](docs/COLD-BACKLOG.md) — post-Step-4 cold storage (intra-family worker topology, twin-worktree benchmarks, `plan`, `vision → skeptic`, Wave C adaptive math)
- **Local-only workspace directory (`notes/`, excluded via [.gitignore](.gitignore)):** review session transcripts (`notes/*-REVIEW.md`), operator Change Cards (`notes/CHANGE-CARDS.md`), skill-hunting notes (`notes/useful-skills.md`), draft logo concept sheets (`notes/assets/`), and the v1 `jkscli` prototype seed (`notes/jkscli-seed/`).
