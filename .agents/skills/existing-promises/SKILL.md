---
name: existing-promises
description: >-
  List what an existing project already promises its users and which check
  protects each promise. Use before agents or people change an unfamiliar or
  long-lived codebase, before a migration or large refactor, or when asked what
  must not break. Works in any repository.
license: MIT
---

# Existing promises

A promise is behavior that someone outside the changed code relies on: a caller, a user, another service, or stored data. Agents break promises that nobody wrote down. This skill produces a short list of them, each with the check that protects it, before the work starts.

Do not change production code. Run only commands that the project already uses for tests, and none that reach a shared or production system.

## 1. Look where others touch the project

Skip what the project does not have.

- **Interfaces:** routes, request and response formats, status codes, public classes and functions, command flags, exit codes, output that scripts parse.
- **Data:** database schema and migrations, file formats, queues and event formats, data written by older versions.
- **Running it:** configuration keys and defaults, environment variables, ports, volumes, start and stop order, supported platforms and versions.
- **Limits:** permissions, time limits, ordering, retries, what happens when a request is sent twice.

Read the tests, the CI configuration, the changelog, the public documentation and the fixes for past bugs. A bug that was fixed once is a promise with a known way to break.

If the planned work is known, start with the promises it can reach.

## 2. Keep only what has evidence

For each promise, name who relies on it and the file and line, test, document or commit that shows it. Put guesses in a separate list of questions. Do not present them as promises.

Odd behavior is a question too. Ask the owner whether it is a bug or something users depend on. Do not decide it yourself.

## 3. Find the check, and see it run

For each promise, find the test that fails when it breaks, and run it. Use one of these states:

- **Checked:** you ran the test and it covers the promise. Say if you also broke the behavior in a throwaway copy and saw the test fail.
- **Not run:** a test exists but could not run here. Say why.
- **No check:** nothing would fail.

A passing suite alone does not make a promise "checked". Read what the test asserts.

## 4. Give the owner a short list

At most 15 rows, with the most damaging break first:

| Promise | Who relies on it | Evidence | Check (command) | State |
|---|---|---|---|---|

Under the table, add:

1. The questions for the owner.
2. For the worst rows without a check, the smallest test that would record today's behavior. Write these tests only if asked.
3. What you did not look at.

Ask the owner to confirm the list. Save it where the project keeps such notes, or give it in your answer if there is no such place.

## 5. Put the checks to work

- Checks that take seconds run before each review.
- All of them run before a merge.
- If agents write the code, keep one or two checks where those agents do not look, so that the code cannot be fitted to them.

In a repository that uses Kvasir, these are `quick_cmd` and `integration_cmd` in `kvasir.toml`, and `holdout_cmd` in the owner's `holdouts.toml`. Add the confirmed promises that a task can reach to the `constraints` of its source, so that workers and reviewers see them.
