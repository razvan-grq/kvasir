---
name: change-card
description: >-
  Append a ~15-line voice-addressable Change Card (CC-nn with W/S/J/B/P spoken
  handles) to notes/CHANGE-CARDS.md after substantive code, spec, formal-model,
  or architecture changes, and answer or act on human questions referencing
  those handles in voice or text.
license: MIT
metadata:
  synthesized_from:
    - blader/humanizer (MIT) — direct engineer prose, zero LLM filler or path dumps
    - jonocbell/agent-decision-log (Apache-2.0) — append-only context & rejected alternatives
    - simonw/showboat (Apache-2.0) — concrete runnable command + decisive output proof
    - backnotprop/pstack create-formal-verification-skill (MIT) — honest scope, shortcuts & blind spots
---

# Voice-Addressable Change Cards (`notes/CHANGE-CARDS.md`)

Normal agent summaries (*"updated 4 files, all tests pass"*) create cognitive debt because they hide **where corners were cut**. A Change Card gives the human short spoken handles (`CC-01`, `W1`, `S1`, `J1`, `B1`, `P1`) so in voice or text they can ask *"wait, `S2` feels off—why did we bound that?"* or *"flip `J1` to the other option"* without dictating file paths or identifier names.

## When to Emit a Card

- **Emit (`append` to `notes/CHANGE-CARDS.md`):** After any substantive edit to `spec/`, `internal/`, `cmd/`, `.agents/skills/`, verification suites, or multi-file project wiring. Read the latest 1–2 cards first so `CC-<nn>` increments cleanly and respects prior decisions.
- **Skip:** Pure Q&A, 1-line typo fixes, or formal cross-family review turns written solely into `notes/*-REVIEW.md`. (`notes/CHANGE-CARDS.md` is an **operator-facing, unreviewed** log—never treat it as a formal review queue.)

## Card Template (Hard ~15-Line Budget)

Append one section to the bottom of `notes/CHANGE-CARDS.md`:

```markdown
## CC-<nn> — <Plain 4–8 Word Title>
- **By:** `<family>` | **At:** `<YYYY-MM-DDTHH:MM+TZ>` | **Scope:** `<step or area>` | **BLUF:** <1 sentence: Before -> After behavior>
- **What changed:**
  - `W1`: <Before -> After domain behavior in plain words; link at most 1–2 key files>
- **Shortcuts & bounds *(mandatory)*:**
  - `S1`: <What was bounded, stubbed, cached, simplified, or deferred to make it run/fit>
- **Judgment calls:**
  - `J1`: <Chosen option — over rejected option, and the 5-word reason>
- **Blind spots *(mandatory)*:**
  - `B1`: <What a green run still does NOT prove>
- **Proof:**
  - `P1`: `<exact runnable command>` -> `<1 decisive output line>`
- **Worth poking at:** <1 concrete question naming the closest handle, e.g. `S1` or `J1`>
```

## Writing Rules (Anti-Cognitive-Debt)

1. **Behavior before identifiers (`humanizer`):** Lead with what the system now allows, refuses, or checks (`Before → After`). Never dump variable lists or filler words (*"comprehensive"*, *"robust"*, *"streamlined"*).
2. **`S` and `B` are non-negotiable:** The `S` (shortcuts/bounds) and `B` (blind spots) lines are the whole point of the card. Never write *"none"* if you bounded state sizes, mocked an OS call, deferred a check, or split a config.
3. **Name the road not taken (`agent-decision-log`):** Every `J` bullet names both what you picked and what you rejected.
4. **Show, don't claim (`showboat`):** `P1` quotes a command the human can re-run and one real metric/exit line—never *"verified everything works"*.
5. **Surface handles in chat:** At the end of your reply, include a compact pointer to the new card (`CC-<nn>`) and its `S`/`J`/`B` handles (or the `Worth poking at:` line) right above the user's mic/input box.

## Answering Spoken Handle Queries

When the user mentions a handle in voice or text (*"tell me about `S2`"*, *"`B1` worries me"*, *"visualize `W1`"*):
1. Resolve bare handles (`S2`, `J1`) against the latest `CC-<nn>` in `notes/CHANGE-CARDS.md` unless an earlier `CC-<nn>` was named.
2. Answer directly on the trade-off or mechanism behind that handle (and use interactive visuals / diagrams when asked to visualize). If the user asks to change a `J` or undo an `S`, execute the change and record the follow-up card.
