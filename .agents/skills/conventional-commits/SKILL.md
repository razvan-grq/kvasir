---
name: conventional-commits
description: >-
  Format every git commit after Commit #1 according to Conventional Commits 1.0.0
  using Kvasir module scopes, atomic diffs, benchstat footers on perf commits,
  and install or run scripts/commit-msg to reject malformed commit messages.
license: MIT
metadata:
  reference: https://www.conventionalcommits.org/en/v1.0.0/
---

# Kvasir Conventional Commits

Every commit **after Commit #1** (the initial baseline check-in of `spec/`, `docs/`, `scripts/`, `.agents/skills/`, `AGENTS.md`, `README.md`, `TODO.md`, and `.gitignore`) MUST follow [Conventional Commits 1.0.0](https://www.conventionalcommits.org/en/v1.0.0/). Never auto-commit without explicit user confirmation or step mandate.

## Header Format (`<= 72` chars)

```text
<type>(<scope>): <imperative lower-case summary without trailing period>
```

- **Allowed `<type>`:** `feat`, `fix`, `refactor`, `perf`, `test`, `docs`, `build`, `ci`, `chore`, `revert` (append `!` before `:` only for breaking schema/CLI changes, paired with a `BREAKING CHANGE: <detail>` footer).
- **Allowed `<scope>`:** `model`, `bus`, `worktree`, `watch`, `cli`, `spec`, `tla`, `docs`, `skills`, `build`, `ci` (omit `(<scope>)` only for repo-wide housekeeping).
- **Summary rules:** Imperative mood (`add`, `enforce`, `reject`, not `added` or `adds`), lower-case start, `<= 72` total header characters, no trailing `.`.

## Body & Evidence Rules

1. **One logical change per commit:** Separate pure refactoring (`refactor(bus): ...`) from behavioral changes (`feat(bus): ...` / `fix(bus): ...`).
2. **Performance commits (`perf(<scope>): ...`):** Body MUST include before/after `go test -bench=... -benchmem` (`ns/op`, `B/op`, `allocs/op` or `benchstat` delta).
3. **Protocol / TLA+ commits (`fix(spec): ...`, `test(tla): ...`):** Body cites the rule ID (`KV-xx`) or review ID (`SR-xx` / `TR-xx`) and `bash spec/tla/verify.sh` status.

## Structural Hook Enforcement (`scripts/commit-msg`)

After `git init` and Commit #1, wire the zero-dependency POSIX `sh` hook so bad headers fail automatically at commit time:

```sh
sh scripts/install-hooks.sh
```
